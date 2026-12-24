import { expect, it, vi } from 'vitest';
import { json, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { clickButton, findControl, mountWithState, setFieldValue, submitForm } from '#test/mount.js';
import ExposurePage from './ExposurePage.svelte';
import ToolCallDetailPage from './ToolCallDetailPage.svelte';
import ToolCallsPage from './ToolCallsPage.svelte';

it.each([
  {
    name: 'tool calls',
    path: '/api/v1/mcp-tool-calls',
    mount: () => mountWithState(ToolCallsPage, {}, { attach: true })
  },
  {
    name: 'provisional exposure',
    path: '/api/v1/execution-debits',
    mount: () => mountWithState(ExposurePage, {}, { attach: true })
  }
])('filters $name by an API key UUID', async ({ path, mount }) => {
  const requestedKey = vi.fn();
  serve((request) => {
    const url = new URL(request.url);
    if (url.pathname === path) requestedKey(url.searchParams.get('api_key_id'));
    return json({ items: [] });
  });
  const { target } = mount();
  const key = crypto.randomUUID();

  setFieldValue(findControl(target, 'API key UUID (optional)'), key);
  clickButton(target, 'Filter');

  await eventually(() => expect(requestedKey).toHaveBeenLastCalledWith(key));
});

it('links per-field validation errors and focuses the first invalid control in ToolCallDetailPage', async () => {
  serve(
    (request) => {
      const url = new URL(request.url);
      if (url.pathname === '/api/v1/mcp-tool-calls/call-1') {
        return json({ id: 'call-1', status: 'outcome_unknown' });
      }
      return json({});
    },
    ['read', 'configure', 'usage']
  );

  const { target } = mountWithState(ToolCallDetailPage, { callID: 'call-1' }, { attach: true });
  await eventually(() => expect(target.querySelector('form')).not.toBeNull());

  const evidence = findControl(target, 'Evidence SHA256 digest', HTMLInputElement);
  const cost = findControl(target, 'Observed cost', HTMLInputElement);
  const charge = findControl(target, 'Observed charge', HTMLInputElement);
  const reviewed = findControl(target, 'I reviewed the evidence and amounts', HTMLInputElement);

  setFieldValue(evidence, 'not-a-digest');
  setFieldValue(cost, '-1');
  setFieldValue(charge, 'abc');
  submitForm(target);

  await eventually(() => {
    for (const control of [evidence, cost, charge, reviewed]) {
      expect(control.getAttribute('aria-invalid')).toBe('true');
      const errorId = control.getAttribute('aria-describedby')?.split(' ').find(Boolean);
      expect(errorId).toBeTruthy();
      const alert = errorId ? target.querySelector<HTMLElement>(`#${CSS.escape(errorId)}`) : null;
      expect(alert?.getAttribute('role')).toBe('alert');
      expect(alert?.textContent?.trim()).toBeTruthy();
    }
    expect(document.activeElement).toBe(evidence);
  });
  expect(target.querySelector('[role="alert"]:not(.field-error)')).toBeNull();
});
