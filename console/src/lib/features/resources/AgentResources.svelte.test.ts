import { describe, expect, it, vi } from 'vitest';
import { routeKeys } from '#lib/domain/routes/api.js';
import { json, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { findButton, mountWithState, reportedError, setFieldValue as setValue } from '#test/mount.js';
import AgentResources from './AgentResources.svelte';

const agentRoute = {
  id: 'route-1',
  slug: 'gemini-agents',
  state: 'active',
  latest_revision: { operations: ['agent_resource'] }
};

function mountAgents(
  onGateway: (request: Request) => Response | Promise<Response>,
  readRoutes = () => json({ items: [agentRoute] })
) {
  serve(
    (request) => {
      const path = new URL(request.url).pathname;
      if (path === '/api/v1/routes') return readRoutes();
      return onGateway(request);
    },
    ['read']
  );

  const { target, client } = mountWithState(AgentResources, undefined, { attach: true });

  const button = (label: string) => findButton(target, label);
  const inputByLabel = <T extends HTMLElement>(label: string) =>
    [...target.querySelectorAll('label')].find((item) => item.textContent?.includes(label))?.control as T | undefined;

  const refreshRoutes = () => client.refetchQueries({ queryKey: routeKeys.all() });

  return { target, button, inputByLabel, refreshRoutes };
}

describe('AgentResources', () => {
  it('rejects malformed JSON before contacting the gateway', async () => {
    const gateway = vi.fn(() => json({}));
    const { target, button, inputByLabel } = mountAgents(gateway);

    await eventually(() => expect(target.querySelector('option[value="gemini-agents"]')).not.toBeNull());

    setValue(inputByLabel<HTMLInputElement>('Inference API key')!, 'olp_key');
    setValue(inputByLabel<HTMLSelectElement>('Published route')!, 'gemini-agents', 'change');
    const definition = inputByLabel<HTMLTextAreaElement>('Agent definition')!;
    setValue(definition, '{broken');

    button('Create agent')?.click();

    await eventually(() => expect(document.activeElement).toBe(definition));
    expect(reportedError(definition)).toBeTruthy();
    expect(gateway).not.toHaveBeenCalled();
  });
});
