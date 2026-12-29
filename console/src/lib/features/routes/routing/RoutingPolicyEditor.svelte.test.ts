import { getAllContexts, mount } from 'svelte';
import { expect, it, vi } from 'vitest';
import { routes, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import {
  findButton,
  findControl,
  mountState,
  mountWithState,
  reportedError,
  setFieldValue,
  submitForm
} from '#test/mount.js';
import RoutingPolicyEditor from './RoutingPolicyEditor.svelte';

it('manages permitted strategies checkboxes and validates policy JSON via JsonField', async () => {
  const saves = vi.fn();
  let currentPolicy: Record<string, unknown> = {
    allowed_strategies: ['weighted'],
    constraints: {},
    defaults: { strategy: 'weighted' },
    custom_flag: true
  };

  serve(
    routes({
      'GET /api/v1/routing-policies/installation/default': () => ({ etag: 'policy-etag-1', policy: currentPolicy }),
      'PUT /api/v1/routing-policies/installation/default': async (request) => {
        const body = (await request.json()) as Record<string, unknown>;
        saves(body);
        currentPolicy = body;
        return { etag: 'policy-etag-2', policy: body };
      }
    }),
    ['read', 'configure']
  );

  const { target } = mountWithState(
    RoutingPolicyEditor,
    { scope: 'installation', id: 'default', canManage: true },
    { attach: true }
  );

  const weighted = await eventually(() => findControl(target, 'Weighted', HTMLInputElement));
  const latency = findControl(target, 'Latency', HTMLInputElement);
  const policyJson = findControl(target, 'Policy configuration', HTMLTextAreaElement);

  expect(weighted.checked).toBe(true);
  expect(latency.checked).toBe(false);

  latency.click();
  await eventually(() => {
    const parsed = JSON.parse(policyJson.value);
    expect(parsed.allowed_strategies).toEqual(['weighted', 'latency']);
    expect(parsed.custom_flag).toBe(true);
  });

  // Format button formats compact valid JSON
  setFieldValue(policyJson, '{"allowed_strategies":["price"],"constraints":{},"defaults":{},"custom_flag":true}');
  const formatButtons = [...target.querySelectorAll<HTMLButtonElement>('button')].filter(
    (button) => button.textContent?.trim() === 'Format'
  );
  const policyFormatButton = formatButtons.at(-1)!;
  policyFormatButton.click();
  await eventually(() => expect(policyJson.value).toContain('\n  "allowed_strategies": [\n    "price"\n  ]'));

  // Invalid JSON shows inline error, pauses checkboxes, and blocks submission
  setFieldValue(policyJson, '{invalid');
  await eventually(() => {
    expect(reportedError(policyJson)).toContain('Invalid JSON');
    expect(target.textContent).toContain('Fix the JSON in Advanced policy and permitted strategies');
  });

  submitForm(target);
  await eventually(() => expect(document.activeElement).toBe(policyJson));
  expect(saves).not.toHaveBeenCalled();

  // Fix JSON and save
  setFieldValue(
    policyJson,
    JSON.stringify({
      allowed_strategies: ['weighted', 'latency'],
      constraints: {},
      defaults: { strategy: 'weighted' },
      custom_flag: true
    })
  );
  await eventually(() => expect(reportedError(policyJson)).toBeUndefined());
  expect(findButton(target, 'Save routing policy')).toBeDefined();

  submitForm(target);
  await eventually(() =>
    expect(saves).toHaveBeenCalledExactlyOnceWith({
      allowed_strategies: ['weighted', 'latency'],
      constraints: {},
      defaults: { strategy: 'weighted' },
      custom_flag: true
    })
  );
});

it('omits nested form and standalone save button when embedded and persists with an explicit etag override', async () => {
  const putIfMatches: string[] = [];
  serve(
    routes({
      'GET /api/v1/routing-policies/api-key/key-1': () => ({
        etag: 'etag-1',
        policy: { allowed_strategies: ['weighted'], constraints: {}, defaults: {} }
      }),
      'PUT /api/v1/routing-policies/api-key/key-1': async (request) => {
        putIfMatches.push(request.headers.get('if-match') ?? '');
        return { etag: 'etag-3', policy: await request.json() };
      }
    }),
    ['read', 'keys']
  );

  const { target, value: editor } = mountState(
    ({ target: host }) =>
      mount(RoutingPolicyEditor, {
        target: host,
        props: { scope: 'api-key', id: 'key-1', canManage: true, embedded: true },
        context: getAllContexts()
      }),
    { attach: true }
  );

  const latency = await eventually(() => findControl(target, 'Latency', HTMLInputElement));
  expect(target.querySelector('form')).toBeNull();
  expect(findButton(target, 'Save routing policy')).toBeUndefined();

  latency.click();
  const result = await editor.save({ etag: 'etag-2', silent: true });

  expect(result).toEqual({ ok: true, etag: 'etag-3' });
  expect(putIfMatches).toEqual(['"etag-2"']);
});
