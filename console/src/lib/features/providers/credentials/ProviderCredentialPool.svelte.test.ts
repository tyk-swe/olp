import { expect, it, vi } from 'vitest';
import { flushSync } from 'svelte';
import { json, routes, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { findButton, mountWithState, setFieldValue, submitForm } from '#test/mount.js';
import { provider as providerFixture } from '#lib/features/providers/test/fixtures.js';
import ProviderCredentialPool from './ProviderCredentialPool.svelte';

const provider = providerFixture({
  etag: 'original',
  configuration: { kind: 'openai', auth_mode: 'api_key', profile_id: 'openai-chat', profile_revision: '1' }
});

const slotsPath = `/api/v1/providers/${provider.id}/credential-slots`;

it('keeps the listed slots in place while a new pool version loads', async () => {
  const slot = { id: 'slot', name: 'primary', enabled: true, priority: 0, weight: 1, credential_version_id: 'version' };
  const reads = vi
    .fn((): Response | Promise<Response> => new Promise(() => {}))
    .mockReturnValueOnce(json({ items: [slot], etag: 'pool', health: {} }));
  serve(routes({ [`GET ${slotsPath}`]: () => reads() }), ['read', 'configure']);
  const props = $state({ provider, canManage: true, onChanged: () => {} });
  const { target } = mountWithState(ProviderCredentialPool, props);
  await eventually(() => expect(findButton(target, 'Validate access')).toHaveProperty('disabled', false));

  props.provider = { ...provider, etag: 'activated' };

  await eventually(() => expect(reads).toHaveBeenCalledTimes(2));
  flushSync();
  expect(target.textContent).toContain('primary');
  expect(findButton(target, 'Validate access')).toHaveProperty('disabled', true);
});

it('retains exact model restrictions when saving an existing slot', async () => {
  const models = ['ensemble-v1,blue', 'model with spaces'];
  const slot = { id: 'slot', name: 'primary', enabled: true, priority: 0, weight: 1, allowed_models: models };
  const save = vi.fn();
  serve(
    routes({
      [`GET ${slotsPath}`]: { items: [slot], etag: 'pool', health: {} },
      [`PUT ${slotsPath}/*`]: async (request) => {
        save(await request.json());
        return { items: [slot], etag: 'pool', health: {} };
      }
    }),
    ['read', 'configure']
  );
  const { target } = mountWithState(ProviderCredentialPool, { provider, canManage: true, onChanged: () => {} });
  const edit = await eventually(() => {
    const button = findButton(target, 'Edit / rotate');
    expect(button).toBeDefined();
    return button!;
  });
  edit.click();
  flushSync();
  setFieldValue(target.querySelector<HTMLInputElement>('input[required]')!, 'renamed');
  submitForm(target);
  await eventually(() =>
    expect(save).toHaveBeenCalledWith(
      expect.objectContaining({ slot: expect.objectContaining({ name: 'renamed', allowed_models: models }) })
    )
  );
});
