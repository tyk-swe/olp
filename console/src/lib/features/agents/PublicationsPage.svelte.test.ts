import { expect, it, vi } from 'vitest';
import { json, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { findButton, mountWithState, setFieldValue } from '#test/mount.js';
import { toasts } from '#lib/components/toasts.svelte.js';
import type { Publication } from './publicationApi';
import { publicationKeys } from '#lib/domain/publications/publicationKeys.js';
import PublicationsPage from './PublicationsPage.svelte';

it('retries publication refresh after a saved write without submitting the write again', async () => {
  const publication: Publication = {
    id: 'prompt',
    project_id: 'project',
    kind: 'prompt',
    name: 'Original',
    etag: 'before',
    revision_id: null,
    retired: false,
    draft: {
      project_id: 'project',
      name: 'Original',
      prompt: {
        messages: [{ role: 'user', content: 'Hello' }],
        variable_schema: {
          type: 'object',
          properties: {},
          required: [],
          additionalProperties: false
        }
      }
    }
  };
  const writes = vi.fn();
  const recovered = vi.fn();
  serve(
    async (request) => {
      const path = new URL(request.url).pathname;
      if (path.endsWith('/project-memberships'))
        return json({
          items: [{ id: 'project', name: 'Project', role: 'manager' }]
        });
      if (request.method === 'PUT') {
        const input = await request.json();
        writes(input);
        return json({
          ...publication,
          name: 'Saved',
          etag: 'after',
          draft: input
        });
      }
      if (path.endsWith('/prompt')) return json(publication);
      if (writes.mock.calls.length && !recovered.mock.calls.length)
        return json({ status: 503, title: 'Refresh unavailable' }, 503);
      return json({ items: [publication] });
    },
    ['read', 'configure']
  );
  const { target } = mountWithState(
    PublicationsPage,
    { kind: 'prompts' },
    {
      configureClient: (client) =>
        client.setQueryDefaults(publicationKeys.root, { retry: false })
    }
  );
  const button = (name: string) => findButton(target, name);
  await eventually(() => expect(button('Open')).toBeDefined());
  button('Open')?.click();
  await eventually(() => expect(target.querySelector('form')).not.toBeNull());
  const name = target.querySelector<HTMLInputElement>('form input');
  expect(name).not.toBeNull();
  if (!name) return;
  setFieldValue(name, 'Saved');
  target
    .querySelector('form')
    ?.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }));
  await eventually(() => expect(button('Retry refresh')?.disabled).toBe(false));
  expect(writes).toHaveBeenCalledOnce();
  expect(name.value).toBe('Saved');
  expect(button('Open')).toBeDefined();
  expect(toasts.items.map((toast) => toast.message)).toContain(
    'Draft saved. Publication is a separate action.'
  );
  recovered();
  button('Retry refresh')?.click();
  await eventually(() => expect(button('Retry refresh')).toBeUndefined());
  expect(writes).toHaveBeenCalledOnce();
  expect(target.textContent).not.toContain(
    'Write saved, but refreshing failed.'
  );
});
