import { tick } from 'svelte';
import { expect, it, vi } from 'vitest';
import { json, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { clickButton, findButton, findControl, mountWithState, reportedError, setFieldValue } from '#test/mount.js';
import RateCardsPanel from './RateCardsPanel.svelte';
import type { RateCard } from './rateCards.js';

const card = { id: 'card-1', owner: { kind: 'installation' }, revisions: [], created_at: '2026-01-01T00:00:00Z' };

function refusal(field: string, message: string) {
  return json(
    { title: 'Invalid request', status: 422, detail: message, errors: { [field]: [{ code: 'invalid', message }] } },
    422
  );
}

function mountPanel(refuse: () => Response | Promise<Response>, ...extraCards: RateCard[]) {
  const written = vi.fn<(path: string, body: unknown) => void>();
  serve(
    async (request) => {
      const path = new URL(request.url).pathname;
      if (request.method === 'POST') {
        written(path, await request.json());
        return refuse();
      }
      if (path === '/api/v1/rate-cards') return json({ items: [card, ...extraCards], next_cursor: null });
      if (path === '/api/v1/organizations') return json({ items: [{ id: 'org-1', name: 'Example organization' }] });
      if (path === '/api/v1/provider-kinds')
        return json({
          items: [
            { kind: 'openai', label: 'OpenAI' },
            { kind: 'anthropic', label: 'Anthropic' }
          ]
        });
      if (path === '/api/v1/provider-vendors')
        return json([{ id: 'vendor', connector: 'openai', name: 'First vendor' }]);
      return json({ items: [], next_cursor: null });
    },
    ['usage', 'settings', 'read', 'access_read']
  );
  const { target } = mountWithState(RateCardsPanel, {}, { attach: true });
  return { target, written };
}

it('asks for the owner at its select before creating a card', async () => {
  const { target, written } = mountPanel(() => refusal('owner.id', 'Use a valid identifier.'));
  const select = (label: string) =>
    [...target.querySelectorAll('label')].find((item) => item.textContent?.trim() === label)!
      .control as HTMLSelectElement;

  setFieldValue(select('Owner kind'), 'organization');
  await eventually(() => expect(target.querySelector('option[value="org-1"]')).not.toBeNull());
  clickButton(target, 'Create card');
  await eventually(() => expect(document.activeElement).toBe(select('Organization')));
  expect(reportedError(select('Organization'))).toBe('Choose the organization this card belongs to.');
  expect(written).not.toHaveBeenCalled();

  setFieldValue(select('Organization'), 'org-1');
  clickButton(target, 'Create card');
  await eventually(() => expect(reportedError(select('Organization'))).toBe('Use a valid identifier.'));
  expect(written).toHaveBeenCalledExactlyOnceWith('/api/v1/rate-cards', {
    owner: { kind: 'organization', id: 'org-1' }
  });
});

it('never publishes a revision that would drop an unfinished price', async () => {
  const { target, written } = mountPanel(() => refusal('prices', 'The pricing window time zone is unknown.'));
  await eventually(() => expect(findButton(target, 'Publish revision')).toBeDefined());
  clickButton(target, 'Publish revision');
  await eventually(() => expect(target.querySelector('.revision-form')).not.toBeNull());
  const form = target.querySelector<HTMLFormElement>('.revision-form')!;
  const submit = () => form.querySelector<HTMLButtonElement>('button[type="submit"]')!.click();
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
    expect(document.activeElement?.textContent?.trim()).toBe('The pricing window time zone is unknown.')
  );
  expect(form.contains(document.activeElement)).toBe(true);
  expect(target.querySelectorAll('[role="alert"]')).toHaveLength(1);
  expect(written).toHaveBeenCalledExactlyOnceWith(
    '/api/v1/rate-cards/card-1/revisions',
    expect.objectContaining({ markup: '1.25', prices: [expect.objectContaining({ model: 'example-model' })] })
  );
});

it('locks the submitted revision until a rejected publish returns it for editing', async () => {
  const response = Promise.withResolvers<Response>();
  const { target, written } = mountPanel(() => response.promise);
  await eventually(() => expect(findButton(target, 'Publish revision')).toBeDefined());
  clickButton(target, 'Publish revision');
  const markup = findControl(target, 'Markup');
  const form = markup.form!;
  setFieldValue(markup, '1.25');
  clickButton(form, 'Add explicit price');
  setFieldValue(findControl(form, 'Model'), 'example-model');

  clickButton(form, 'Publish revision');
  await eventually(() => expect(written).toHaveBeenCalledTimes(1));
  const controls = [...form.querySelectorAll('input, select, button')];
  expect(controls.filter((control) => !control.matches(':disabled'))).toEqual([]);

  response.resolve(refusal('markup', 'Choose a different markup.'));
  await eventually(() => expect(reportedError(markup)).toBe('Choose a different markup.'));
  expect(markup.value).toBe('1.25');
  expect(findControl(form, 'Model').value).toBe('example-model');
  expect(controls.filter((control) => control.matches(':disabled'))).toEqual([]);
});

it.each(['switching cards', 'reopening a card'])('clears the unpublished revision when %s', async (transition) => {
  const { target, written } = mountPanel(() => refusal('markup', 'Unexpected revision write.'), {
    ...card,
    id: 'card-2',
    owner: { kind: 'project', project_id: 'a' }
  });
  const rows = () => target.querySelectorAll('tbody tr');
  await eventually(() => expect(rows()).toHaveLength(2));
  const [first, second] = rows();
  clickButton(first, 'Publish revision');
  const markup = findControl(target, 'Markup');
  const form = markup.form!;
  setFieldValue(markup, '1.25');
  setFieldValue(findControl(form, 'Effective at'), '2099-01-01T12:00');
  clickButton(form, 'Add explicit price');
  setFieldValue(findControl(form, 'Model'), 'example-model');
  await tick();

  const reopen = transition === 'reopening a card';
  if (reopen) clickButton(first, 'Close');
  clickButton(reopen ? first : second, 'Publish revision');
  const nextMarkup = findControl(target, 'Markup');
  const nextForm = nextMarkup.form!;
  expect.soft(nextMarkup.value).toBe('');
  expect.soft(findControl(nextForm, 'Effective at').value).toBe('');
  expect.soft(findButton(nextForm, 'Remove price')).toBeUndefined();
  clickButton(nextForm, 'Publish revision');
  expect(reportedError(nextMarkup)).toBe('A revision needs a markup.');
  expect(written).not.toHaveBeenCalled();
});

it('keeps previous rate cards read only while the next page loads', async () => {
  serve(
    (request) => {
      const url = new URL(request.url);
      if (url.pathname === '/api/v1/provider-vendors') return json([]);
      if (url.pathname !== '/api/v1/rate-cards') return json({ items: [], next_cursor: null });
      return url.searchParams.has('cursor')
        ? new Promise<Response>(() => {})
        : json({ items: [card], next_cursor: 'older' });
    },
    ['usage', 'settings', 'read', 'access_read']
  );
  const { target } = mountWithState(RateCardsPanel, {}, { attach: true });
  await eventually(() => expect(findButton(target, 'Publish revision')?.disabled).toBe(false));
  clickButton(target, 'Publish revision');
  await eventually(() => expect(target.querySelector('.revision-form')).not.toBeNull());
  const form = target.querySelector<HTMLFormElement>('.revision-form')!;
  clickButton(form, 'Add explicit price');

  clickButton(target, 'Next');

  await eventually(() => expect(findButton(form, 'Add explicit price')?.disabled).toBe(true));
  expect(findButton(form, 'Remove price')?.disabled).toBe(true);
  expect(findButton(form, 'Publish revision')?.disabled).toBe(true);
});

it('publishes each explicit price with only what was typed into it', async () => {
  const { target, written } = mountPanel(() => refusal('prices', 'The pricing window time zone is unknown.'));
  await eventually(() => expect(findButton(target, 'Publish revision')).toBeDefined());
  clickButton(target, 'Publish revision');
  await eventually(() => expect(target.querySelector('.revision-form')).not.toBeNull());
  const form = target.querySelector<HTMLFormElement>('.revision-form')!;
  setFieldValue(findControl(form, 'Markup'), '1.25');
  clickButton(form, 'Add explicit price');
  clickButton(form, 'Add explicit price');
  const price = (position: number) =>
    [...form.querySelectorAll('legend')].find((legend) => legend.textContent?.trim() === `Explicit price ${position}`)!
      .parentElement!;

  setFieldValue(findControl(price(1), 'Model'), 'first-model');
  setFieldValue(findControl(price(2), 'Model'), 'second-model');
  setFieldValue(findControl(price(1), 'Input / million'), '1.00');
  setFieldValue(findControl(price(2), 'Output / million'), '2.00');
  await eventually(() => expect(price(1).querySelector('option[value="vendor"]')).not.toBeNull());
  setFieldValue(findControl(price(1), 'Vendor scope', HTMLSelectElement), 'vendor');
  setFieldValue(findControl(price(2), 'Vendor scope', HTMLSelectElement), 'vendor');
  setFieldValue(findControl(price(2), 'Provider kind', HTMLSelectElement), 'anthropic');
  clickButton(price(2), 'Add tool fee');
  setFieldValue(findControl(price(2), 'Tool name'), 'web_search');
  setFieldValue(findControl(price(2), 'Fee'), '0.01');
  form.querySelector<HTMLButtonElement>('button[type="submit"]')!.click();

  await eventually(() =>
    expect(written).toHaveBeenCalledExactlyOnceWith(
      '/api/v1/rate-cards/card-1/revisions',
      expect.objectContaining({
        prices: [
          expect.objectContaining({
            model: 'first-model',
            vendor_id: 'vendor',
            input_per_million: '1.00',
            output_per_million: null,
            tool_calls: null
          }),
          expect.objectContaining({
            model: 'second-model',
            provider_kind: 'anthropic',
            vendor_id: null,
            input_per_million: null,
            output_per_million: '2.00',
            tool_calls: { web_search: '0.01' }
          })
        ]
      })
    )
  );
});

it('loads project memberships for non-owners and skips editor queries for read-only users', async () => {
  const paths = vi.fn<(path: string) => void>();
  serve(
    (request) => {
      const path = new URL(request.url).pathname;
      paths(path);
      if (path === '/api/v1/projects') return json({ title: 'Forbidden', status: 403 }, 403);
      if (path === '/api/v1/rate-cards') return json({ items: [card], next_cursor: null });
      if (path === '/api/v1/project-memberships')
        return json({ items: [{ id: 'proj-1', name: 'Operator project', role: 'manager' }] });
      return json({ items: [] });
    },
    ['usage', 'read']
  );
  const readOnly = mountWithState(RateCardsPanel, {}, { attach: true });
  await eventually(() => expect(readOnly.target.querySelector('tbody')?.textContent).toContain('Installation'));
  expect(paths).not.toHaveBeenCalledWith('/api/v1/project-memberships');
  expect(paths).not.toHaveBeenCalledWith('/api/v1/organizations');
  expect(paths).not.toHaveBeenCalledWith('/api/v1/projects');
});
