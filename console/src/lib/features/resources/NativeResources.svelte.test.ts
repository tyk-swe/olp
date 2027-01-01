import { webcrypto } from 'node:crypto';
import { flushSync } from 'svelte';
import { describe, expect, it, vi } from 'vitest';
import { json, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import {
  clickButton,
  findButton,
  findControl,
  mountWithState,
  setFieldValue as setValue,
  submitForm
} from '#test/mount.js';
import NativeResources from './NativeResources.svelte';
import { nativeEndpoint } from './test/fixtures';

const hex32 = (digit: string) => digit.repeat(32);

const contracts = {
  endpoints: [
    nativeEndpoint(),
    nativeEndpoint({ action: 'get', method: 'GET', pattern: '/v1/fine_tuning/jobs/{id}', metered: false })
  ]
};

const trainingRoute = {
  id: 'route-1',
  slug: 'training',
  state: 'active',
  latest_revision: { operations: ['fine_tuning'] }
};

function mountNative(handler: (request: Request) => Response | Promise<Response>) {
  serve(handler, ['read']);

  const { target } = mountWithState(NativeResources);

  const control = <T extends HTMLElement>(label: string) =>
    [...target.querySelectorAll('label')].find((item) => item.textContent?.includes(label))?.control as T | undefined;
  const button = (label: string) => findButton(target, label);

  return { target, control, button };
}

describe('NativeResources', () => {
  it.each([
    {
      operation: 'vector_store',
      surface: 'openai',
      action: 'update',
      method: 'POST',
      root: '/v1/vector_stores',
      body: '{"expires_after":{"anchor":"last_active_at","days":1}}'
    },
    {
      operation: 'context_cache',
      surface: 'gemini',
      action: 'patch',
      method: 'PATCH',
      root: '/gemini/v1beta/cachedContents',
      body: '{"ttl":"3600s"}'
    }
  ])('rotates keys only for a confirmed $operation rejection', async ({ operation, root, body, ...endpoint }) => {
    const id = `${operation}_${hex32('1')}`;
    const submissionKeys: (string | null)[] = [];
    const failures = [
      new Response('Unconfirmed rejection', { status: 400 }),
      new Response('Definitive rejection', { status: 400, headers: { 'X-OLP-Mutation-Status': 'not_accepted' } }),
      new Response('Provider outage', { status: 503 }),
      new Response('idempotency_conflict', { status: 409 }),
      new Response('submission_unknown', { status: 409 }),
      new Response('Gateway timeout', { status: 504 }),
      new Response('Conflict after timeout', { status: 409 })
    ];
    const { target, control } = mountNative((request) => {
      const path = new URL(request.url).pathname;
      if (path === '/api/v1/provider-resource-contracts')
        return json({
          endpoints: [
            { ...endpoint, operation, kind: operation, pattern: `${root}/{id}`, ancestors: [], metered: true }
          ]
        });
      if (path === '/api/v1/routes') return json({ items: [] });
      expect(path).toBe(`${root}/${id}`);
      expect(request.method).toBe(endpoint.method);
      const response = failures[submissionKeys.length];
      submissionKeys.push(request.headers.get('Idempotency-Key'));
      return response;
    });

    await eventually(() => expect(control('Request body')).toBeDefined());
    setValue(control<HTMLInputElement>('Inference API key')!, 'test-key');
    setValue(control<HTMLInputElement>(`${operation.replaceAll('_', ' ')} ID`)!, id);
    setValue(control<HTMLTextAreaElement>('Request body')!, body);

    for (const failure of failures) {
      const text = await failure.clone().text();
      submitForm(target);
      await eventually(() => expect(target.querySelector('[role="alert"]')?.textContent).toContain(text));
    }
    const [first, refused, retried] = submissionKeys;
    expect(first).toBeTruthy();
    expect(refused).toBe(first);
    expect(retried).toBeTruthy();
    expect(retried).not.toBe(refused);
    expect(submissionKeys.slice(3)).toEqual([retried, retried, retried, retried]);
  });

  it('shows a retryable QueryView error when contracts fail to load', async () => {
    let attempts = 0;
    const { target, button } = mountNative((request) => {
      const path = new URL(request.url).pathname;
      if (path === '/api/v1/routes') return json({ items: [trainingRoute] });
      attempts += 1;
      if (attempts === 1) return json({ title: 'Contracts down' }, 500);
      return json(contracts);
    });

    await eventually(() => expect(target.querySelector('[role="alert"]')?.textContent).toContain('Contracts down'));
    button('Retry')?.click();

    await eventually(() => expect(target.querySelector('form')).not.toBeNull());
  });

  it('uses KeyValueField for query parameters while preserving non-string JSON values', async () => {
    let requestedUrl: URL | undefined;
    const { target, control } = mountNative((request) => {
      const url = new URL(request.url);
      if (url.pathname === '/api/v1/provider-resource-contracts') {
        return json({
          endpoints: [
            nativeEndpoint({ action: 'list', method: 'GET', pattern: '/v1/fine_tuning/jobs', metered: false })
          ]
        });
      }
      if (url.pathname === '/api/v1/routes') return json({ items: [trainingRoute] });
      requestedUrl = url;
      return json({ data: [] });
    });

    await eventually(() => expect(findButton(target, 'Add field')).toBeDefined());
    setValue(control<HTMLInputElement>('Inference API key')!, 'test-key');

    const queryJson = findControl(target, 'Query parameters (JSON)', HTMLTextAreaElement);
    setValue(queryJson, JSON.stringify({ tags: ['alpha', 'beta'] }));

    clickButton(target, 'Add field');
    setValue(findControl(target, 'Field 1 key'), 'limit');
    setValue(findControl(target, 'Field 1 value'), '25');

    submitForm(target);
    await eventually(() => expect(requestedUrl).toBeDefined());
    expect(requestedUrl?.searchParams.get('limit')).toBe('25');
    expect(requestedUrl?.searchParams.getAll('tags')).toEqual(['alpha', 'beta']);
  });

  it('uses KeyValueField for skill multipart text fields and hides multipart fields for container_file uploads', async () => {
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
    let capturedFormData: FormData | undefined;
    const skillRoute = {
      id: 'route-skill',
      slug: 'skills-route',
      state: 'active',
      latest_revision: { operations: ['skill'] }
    };
    const containerRoute = {
      id: 'route-container',
      slug: 'container-route',
      state: 'active',
      latest_revision: { operations: ['container_file'] }
    };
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

    const { target, control } = mountNative((request) => {
      const url = new URL(request.url);
      if (url.pathname === '/api/v1/provider-resource-contracts') {
        return json({ endpoints: [skillEndpoint, containerFileEndpoint] });
      }
      if (url.pathname === '/api/v1/routes') return json({ items: [skillRoute, containerRoute] });
      return json({ id: `skill_${hex32('a')}` });
    });
    const baseFetch = globalThis.fetch;
    globalThis.fetch = ((input: RequestInfo | URL, init?: RequestInit) => {
      if (init?.body instanceof FormData) {
        capturedFormData = init.body;
        return Promise.resolve(json({ id: `skill_${hex32('a')}` }));
      }
      return baseFetch(input, init);
    }) as typeof fetch;

    await eventually(() => {
      expect(target.textContent).toContain('Multipart text fields');
      expect(
        findControl(target, 'Published route', HTMLSelectElement).querySelector('option[value="skills-route"]')
      ).not.toBeNull();
    });
    setValue(control<HTMLInputElement>('Inference API key')!, 'test-key');
    setValue(findControl(target, 'Published route', HTMLSelectElement), 'skills-route');

    // Add a multipart text field row (the second KeyValueField is Multipart text fields)
    const addButtons = [...target.querySelectorAll('button')].filter((b) => b.textContent?.trim() === 'Add field');
    expect(addButtons).toHaveLength(2);
    addButtons[1].click();
    flushSync();

    const multipartCard = [...target.querySelectorAll('fieldset.kv-card')].find((el) =>
      el.querySelector('legend')?.textContent?.includes('Multipart text fields')
    );
    expect(multipartCard).toBeDefined();
    const kvInputs = [...multipartCard!.querySelectorAll<HTMLInputElement>('input')];
    setValue(kvInputs[0], 'display_title');
    setValue(kvInputs[1], 'Release helper');

    const skillFileInput = target.querySelector<HTMLInputElement>('input[type="file"]')!;
    const skillFile = new File(['console.log("hi")'], 'skill.js', { type: 'text/javascript' });
    Object.defineProperty(skillFileInput, 'files', { value: [skillFile], configurable: true });
    skillFileInput.dispatchEvent(new Event('change', { bubbles: true }));
    flushSync();

    submitForm(target);
    await eventually(() => {
      expect(target.querySelector('[role="alert"]')?.textContent).toBeUndefined();
      expect(capturedFormData).toBeDefined();
    });
    expect(capturedFormData?.get('display_title')).toBe('Release helper');
    expect(capturedFormData?.getAll('files[]')).toHaveLength(1);

    // Switch to container_file endpoint: Request body (native JSON) shown initially, hidden when upload is checked
    setValue(findControl(target, 'Resource family', HTMLSelectElement), 'container_file');
    await eventually(() => expect(control('Request body (native JSON)')).toBeDefined());
    setValue(control<HTMLTextAreaElement>('Request body (native JSON)')!, '{"file_id":"file_123"}');

    const uploadCheckbox = findControl(target, 'Upload a file instead of referencing an existing file');
    uploadCheckbox.checked = true;
    uploadCheckbox.dispatchEvent(new Event('change', { bubbles: true }));
    flushSync();

    expect(control('Request body (native JSON)')).toBeUndefined();
    expect(target.textContent).not.toContain('Multipart text fields');

    // Uploading a container file succeeds without stale body error
    capturedFormData = undefined;
    setValue(control<HTMLInputElement>('container parent ID')!, `container_${hex32('2')}`);
    const containerFileInput = target.querySelector<HTMLInputElement>('input[type="file"]')!;
    const containerFile = new File(['hello'], 'notes.txt', { type: 'text/plain' });
    Object.defineProperty(containerFileInput, 'files', { value: [containerFile], configurable: true });
    containerFileInput.dispatchEvent(new Event('change', { bubbles: true }));
    flushSync();

    submitForm(target);
    await eventually(() => expect(capturedFormData).toBeDefined());
    expect((capturedFormData as FormData | undefined)?.getAll('file')).toHaveLength(1);
  });

  it('clears stale parents and resource ID when switching endpoints and shows 64 MiB upload hint', async () => {
    const containerFileGet = nativeEndpoint({
      operation: 'container_file',
      surface: 'openai',
      kind: 'container_file',
      action: 'get',
      method: 'GET',
      pattern: '/v1/containers/{parent0}/files/{id}',
      ancestors: ['container'],
      metered: false
    });
    const containerFileDelete = nativeEndpoint({
      operation: 'container_file',
      surface: 'openai',
      kind: 'container_file',
      action: 'delete',
      method: 'DELETE',
      pattern: '/v1/containers/{parent0}/files/{id}',
      ancestors: ['container'],
      metered: false
    });
    const skillCreate = nativeEndpoint({
      operation: 'skill',
      surface: 'anthropic',
      kind: 'skill',
      action: 'create',
      method: 'POST',
      pattern: '/anthropic/v1/skills',
      metered: false
    });

    const { target, control } = mountNative((request) => {
      const url = new URL(request.url);
      if (url.pathname === '/api/v1/provider-resource-contracts') {
        return json({ endpoints: [containerFileGet, containerFileDelete, skillCreate] });
      }
      return json({ items: [] });
    });

    await eventually(() => expect(control('container parent ID')).toBeDefined());
    setValue(control<HTMLInputElement>('container parent ID')!, `container_${hex32('1')}`);
    setValue(control<HTMLInputElement>('container file ID')!, `container_file_${hex32('2')}`);

    // Switch action within the same family: both parent ID and resource ID clear
    setValue(findControl(target, 'Action', HTMLSelectElement), 'DELETE /v1/containers/{parent0}/files/{id}');
    flushSync();

    expect(control<HTMLInputElement>('container parent ID')!.value).toBe('');
    expect(control<HTMLInputElement>('container file ID')!.value).toBe('');

    // Switch to skill create: shows 64 MiB total upload hint
    setValue(findControl(target, 'Resource family', HTMLSelectElement), 'skill');
    await eventually(() => expect(target.textContent).toContain('64 MiB total.'));
    expect(target.textContent).not.toMatch(/(?<!\d)4 MiB total\./);
  });
});
