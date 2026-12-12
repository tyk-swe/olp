import { expect, it, vi } from 'vitest';
import { json, managerMembership, problem, routes, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { findButton, findControl, mountWithState, setFieldValue, submitForm } from '#test/mount.js';
import { toasts } from '#lib/components/toasts.svelte.js';
import { publication as publicationFixture } from '#lib/features/agents/test/fixtures.js';
import { publicationKeys } from '#lib/domain/publications/publicationKeys.js';
import PublicationsPage from './PublicationsPage.svelte';

it('retries publication refresh after a saved write without submitting the write again', async () => {
  const publication = publicationFixture({
    project_id: 'project',
    kind: 'prompt',
    name: 'Original',
    revision_id: null,
    draft: {
      project_id: 'project',
      name: 'Original',
      prompt: {
        messages: [{ role: 'user', content: 'Hello' }],
        variable_schema: { type: 'object', properties: {}, required: [], additionalProperties: false }
      }
    }
  });
  const writes = vi.fn();
  const recovered = vi.fn();
  serve(
    routes({
      ...managerMembership,
      [`PUT /api/v1/prompts/${publication.id}`]: async (request) => {
        const input = await request.json();
        writes(input);
        return json({ ...publication, name: 'Saved', etag: 'after', draft: input });
      },
      [`GET /api/v1/prompts/${publication.id}`]: publication,
      'GET /api/v1/prompts': () =>
        writes.mock.calls.length && !recovered.mock.calls.length
          ? problem(503, 'Refresh unavailable')
          : { items: [publication] }
    }),
    ['read', 'configure']
  );
  const { target } = mountWithState(
    PublicationsPage,
    { kind: 'prompts' },
    { configureClient: (client) => client.setQueryDefaults(publicationKeys.root, { retry: false }) }
  );
  const button = (name: string) => findButton(target, name);
  await eventually(() => expect(button('Open')).toBeDefined());
  button('Open')?.click();
  await eventually(() => expect(target.querySelector('form')).not.toBeNull());
  const name = findControl(target, 'Name');
  setFieldValue(name, 'Saved');
  submitForm(target);
  await eventually(() => expect(button('Retry refresh')?.disabled).toBe(false));
  expect(writes).toHaveBeenCalledOnce();
  expect(name.value).toBe('Saved');
  expect(button('Open')).toBeDefined();
  expect(toasts.items.map((toast) => toast.message)).toContain('Draft saved. Publication is a separate action.');
  recovered();
  button('Retry refresh')?.click();
  await eventually(() => expect(button('Retry refresh')).toBeUndefined());
  expect(writes).toHaveBeenCalledOnce();
  expect(target.textContent).not.toContain('Write saved, but refreshing failed.');
});
