import { expect, it, vi } from 'vitest';
import { json, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import {
  clickButton,
  findButton,
  findControl,
  mountWithState,
  reportedError,
  setFieldValue
} from '#test/mount.js';
import RateCardsPanel from './RateCardsPanel.svelte';

const card = {
  id: 'card-1',
  owner: { kind: 'installation' },
  revisions: [],
  created_at: '2026-01-01T00:00:00Z'
};

function refusal(field: string, message: string) {
  return json(
    {
      title: 'Invalid request',
      status: 422,
      detail: message,
      errors: { [field]: [{ code: 'invalid', message }] }
    },
    422
  );
}

function mountPanel(refuse: () => Response) {
  const written = vi.fn<(path: string, body: unknown) => void>();
  serve(
    async (request) => {
      const path = new URL(request.url).pathname;
      if (request.method === 'POST') {
        written(path, await request.json());
        return refuse();
      }
      if (path === '/api/v1/rate-cards')
        return json({ items: [card], next_cursor: null });
      if (path === '/api/v1/organizations')
        return json({ items: [{ id: 'org-1', name: 'Example organization' }] });
      if (path === '/api/v1/provider-kinds')
        return json({ items: [{ kind: 'openai', label: 'OpenAI' }] });
      if (path === '/api/v1/provider-vendors') return json([]);
      return json({ items: [], next_cursor: null });
    },
    ['usage', 'settings', 'read', 'access_read']
  );
  const { target } = mountWithState(RateCardsPanel, {}, { attach: true });
  return { target, written };
}

it('asks for the owner at its select before creating a card', async () => {
  const { target, written } = mountPanel(() =>
    refusal('owner.id', 'Use a valid identifier.')
  );
  const select = (label: string) =>
    [...target.querySelectorAll('label')].find(
      (item) => item.textContent?.trim() === label
    )!.control as HTMLSelectElement;

  setFieldValue(select('Owner kind'), 'organization');
  await eventually(() =>
    expect(target.querySelector('option[value="org-1"]')).not.toBeNull()
  );
  clickButton(target, 'Create card');
  await eventually(() =>
    expect(document.activeElement).toBe(select('Organization'))
  );
  expect(reportedError(select('Organization'))).toBe(
    'Choose the organization this card belongs to.'
  );
  expect(written).not.toHaveBeenCalled();

  setFieldValue(select('Organization'), 'org-1');
  clickButton(target, 'Create card');
  await eventually(() =>
    expect(reportedError(select('Organization'))).toBe(
      'Use a valid identifier.'
    )
  );
  expect(written).toHaveBeenCalledExactlyOnceWith('/api/v1/rate-cards', {
    owner: { kind: 'organization', id: 'org-1' }
  });
});

it('never publishes a revision that would drop an unfinished price', async () => {
  const { target, written } = mountPanel(() =>
    refusal('prices', 'The pricing window time zone is unknown.')
  );
  await eventually(() =>
    expect(findButton(target, 'Publish revision')).toBeDefined()
  );
  clickButton(target, 'Publish revision');
  await eventually(() =>
    expect(target.querySelector('.revision-form')).not.toBeNull()
  );
  const form = target.querySelector<HTMLFormElement>('.revision-form')!;
  const submit = () =>
    form.querySelector<HTMLButtonElement>('button[type="submit"]')!.click();
  setFieldValue(findControl(form, 'Markup'), '1.25');
  clickButton(form, 'Add explicit price');

  submit();
  const model = findControl(form, 'Model');
  await eventually(() => expect(document.activeElement).toBe(model));
  expect(reportedError(model)).toBe('Enter a model.');
  expect(written).not.toHaveBeenCalled();

  setFieldValue(model, 'example-model');
  submit();
  await eventually(() =>
    expect(document.activeElement?.textContent?.trim()).toBe(
      'The pricing window time zone is unknown.'
    )
  );
  expect(form.contains(document.activeElement)).toBe(true);
  expect(target.querySelectorAll('[role="alert"]')).toHaveLength(1);
  expect(written).toHaveBeenCalledExactlyOnceWith(
    '/api/v1/rate-cards/card-1/revisions',
    expect.objectContaining({
      markup: '1.25',
      prices: [expect.objectContaining({ model: 'example-model' })]
    })
  );
});

it('keeps previous rate cards read only while the next page loads', async () => {
  serve(
    (request) => {
      const url = new URL(request.url);
      if (url.pathname === '/api/v1/provider-vendors') return json([]);
      if (url.pathname !== '/api/v1/rate-cards')
        return json({ items: [], next_cursor: null });
      return url.searchParams.has('cursor')
        ? new Promise<Response>(() => {})
        : json({ items: [card], next_cursor: 'older' });
    },
    ['usage', 'settings', 'read', 'access_read']
  );
  const { target } = mountWithState(RateCardsPanel, {}, { attach: true });
  await eventually(() =>
    expect(findButton(target, 'Publish revision')?.disabled).toBe(false)
  );
  clickButton(target, 'Publish revision');
  await eventually(() =>
    expect(target.querySelector('.revision-form')).not.toBeNull()
  );
  const form = target.querySelector<HTMLFormElement>('.revision-form')!;
  clickButton(form, 'Add explicit price');

  clickButton(target, 'Next');

  await eventually(() =>
    expect(findButton(form, 'Add explicit price')?.disabled).toBe(true)
  );
  expect(findButton(form, 'Remove price')?.disabled).toBe(true);
  expect(findButton(form, 'Publish revision')?.disabled).toBe(true);
});
