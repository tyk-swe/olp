import { flushSync } from 'svelte';
import { expect, it, vi } from 'vitest';
import { routes, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { findButton, findControl, mountWithState, reportedError, setFieldValue, submitForm } from '#test/mount.js';
import RoutingPolicyEditor from './RoutingPolicyEditor.svelte';

function findDetailsBySummary(root: HTMLElement, text: string): HTMLDetailsElement {
  const details = [...root.querySelectorAll<HTMLDetailsElement>('details.advanced')].find((el) =>
    el.querySelector('summary')?.textContent?.includes(text)
  );
  if (!details) throw new Error(`Missing details disclosure for "${text}"`);
  return details;
}

it('manages permitted strategies checkboxes, exposes a single Policy configuration JSON editor, and collapses empty Required constraints', async () => {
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
      },
      'GET /api/v1/provider-vendors': () => [{ id: 'anthropic', name: 'Anthropic', connector: 'anthropic' }],
      'GET /api/v1/providers': () => ({
        items: [{ id: '00000000-0000-4000-8000-000000000010', name: 'Anthropic EU', kind: 'anthropic' }],
        next_cursor: null
      })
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

  // Required constraints starts collapsed when empty
  const constraintsDetails = findDetailsBySummary(target, 'Required constraints');
  expect(constraintsDetails.open).toBe(false);
  expect(constraintsDetails.querySelector('summary')?.textContent).toContain('(No rules configured)');

  // Open More routing options and Required constraints to confirm zero nested Preferences JSON editors exist
  const moreOptions = findDetailsBySummary(target, 'More routing options');
  moreOptions.open = true;
  moreOptions.dispatchEvent(new Event('toggle'));
  constraintsDetails.open = true;
  constraintsDetails.dispatchEvent(new Event('toggle'));
  flushSync();

  expect(target.querySelectorAll('textarea')).toHaveLength(1);
  expect(target.textContent).not.toContain('Preferences JSON');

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
  expect(formatButtons).toHaveLength(1);
  formatButtons[0].click();
  await eventually(() => expect(policyJson.value).toContain('\n  "allowed_strategies": [\n    "price"\n  ]'));

  // Invalid JSON shows inline error, pauses checkboxes, and blocks submission
  setFieldValue(policyJson, '{invalid');
  await eventually(() => {
    expect(reportedError(policyJson)).toContain('Invalid JSON');
    expect(target.textContent).toContain('Fix the JSON in Edit policy as JSON');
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
      defaults: { strategy: 'weighted', only: ['vendor:anthropic'] },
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
      defaults: { strategy: 'weighted', only: ['vendor:anthropic'] },
      custom_flag: true
    })
  );
});

it('automatically opens Required constraints when existing policy constraints are present', async () => {
  serve(
    routes({
      'GET /api/v1/routing-policies/installation/default': () => ({
        etag: 'policy-etag-1',
        policy: {
          allowed_strategies: null,
          constraints: { only: ['vendor:anthropic'] },
          defaults: { strategy: 'latency' }
        }
      }),
      'GET /api/v1/provider-vendors': () => [{ id: 'anthropic', name: 'Anthropic', connector: 'anthropic' }],
      'GET /api/v1/providers': () => ({ items: [], next_cursor: null })
    }),
    ['read', 'configure']
  );

  const { target } = mountWithState(
    RoutingPolicyEditor,
    { scope: 'installation', id: 'default', canManage: true },
    { attach: true }
  );

  const constraintsDetails = await eventually(() => {
    const details = findDetailsBySummary(target, 'Required constraints');
    expect(details.open).toBe(true);
    return details;
  });

  expect(constraintsDetails.querySelector('summary')?.textContent).toContain('(1 rule configured)');
  expect(target.querySelectorAll('textarea')).toHaveLength(1);
});
