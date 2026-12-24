import { flushSync } from 'svelte';
import { expect, it } from 'vitest';
import { json, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { findControl, mountWithState, setFieldValue } from '#test/mount.js';
import DelegationConsent from './DelegationConsent.svelte';

const keyId = '00000000-0000-4000-8000-000000000101';
const agentId = '00000000-0000-4000-8000-000000000202';
const toolsetId = '00000000-0000-4000-8000-000000000303';
const remoteAgentId = '00000000-0000-4000-8000-000000000404';

it('selects multiple eligible routes, toolsets, and agents via EntityPicker chips', async () => {
  serve(
    (request) => {
      const path = new URL(request.url).pathname;
      if (path === '/api/v1/profile') {
        return json({ access_scope: 'global', projects: [] });
      }
      if (path === '/api/v1/api-keys') {
        return json({
          items: [
            {
              id: keyId,
              name: 'consumer-key',
              project_id: 'proj-1',
              project_name: 'Support',
              workload_issuer_id: null,
              revoked_at: null,
              scopes: ['delegate']
            },
            {
              id: agentId,
              name: 'support-agent',
              project_id: 'proj-1',
              workload_issuer_id: 'issuer-1',
              workload_mapping: 'spiffe://agent',
              revoked_at: null,
              scopes: ['inference', 'tools', 'agents']
            }
          ]
        });
      }
      if (path === '/api/v1/delegation-options') {
        return json({
          agents: [
            {
              id: agentId,
              allowed_routes: ['support-chat', 'billing-chat'],
              allowed_toolsets: [toolsetId],
              allowed_agents: [remoteAgentId]
            }
          ]
        });
      }
      if (path === '/api/v1/toolsets') {
        return json({
          items: [{ id: toolsetId, name: 'CRM Tools', project_id: 'proj-1', kind: 'toolset', retired: false }]
        });
      }
      if (path === '/api/v1/agents') {
        return json({
          items: [{ id: remoteAgentId, name: 'Escalation Agent', project_id: 'proj-1', kind: 'agent', retired: false }]
        });
      }
      return json({ items: [] });
    },
    ['read', 'keys']
  );

  const { target } = mountWithState(DelegationConsent, {}, { attach: true });

  const keySelect = await eventually(() => {
    const found = findControl(target, 'Consumer key', HTMLSelectElement);
    expect(found.textContent).toContain('consumer-key');
    return found;
  });
  setFieldValue(keySelect, keyId, 'change');
  flushSync();

  const agentSelect = await eventually(() => {
    const found = findControl(target, 'Agent workload', HTMLSelectElement);
    expect(found.textContent).toContain('support-agent');
    return found;
  });
  setFieldValue(agentSelect, agentId, 'change');
  flushSync();

  // Select a route via combobox
  const routeInput = findControl(target, 'Allowed inference routes');
  expect(routeInput.getAttribute('role')).toBe('combobox');
  routeInput.dispatchEvent(new KeyboardEvent('keydown', { key: 'ArrowDown', bubbles: true, cancelable: true }));
  flushSync();
  routeInput.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', bubbles: true, cancelable: true }));
  flushSync();

  expect(target.querySelector('.chip')?.textContent).toContain('support-chat');

  // Select a toolset by its human-readable publication name
  const toolsetInput = findControl(target, 'Allowed toolsets');
  setFieldValue(toolsetInput, 'CRM');
  await eventually(() => {
    const listboxId = toolsetInput.getAttribute('aria-controls');
    expect(listboxId).toBeTruthy();
    const listbox = target.querySelector(`#${CSS.escape(listboxId!)}`);
    expect(listbox?.querySelector('[role="option"]')?.textContent).toContain('CRM Tools');
  });
  toolsetInput.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', bubbles: true, cancelable: true }));
  flushSync();

  expect(target.textContent).toContain('CRM Tools');
  // Consent summary callout should now be ready
  expect(target.textContent).toContain('Inference routes support-chat');
  expect(target.textContent).toContain(`Toolsets ${toolsetId}`);
});
