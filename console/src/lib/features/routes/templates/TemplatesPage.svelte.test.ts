import { routeKeys } from '#lib/domain/routes/routeKeys.js';
import { listRoutePage } from '#lib/domain/routes/api.js';
import { listRouteDraftPage } from '#lib/features/routes/api.js';
import { expect, it, vi } from 'vitest';
import { flushSync } from 'svelte';
import { json, managerMembership, problem, routes, serve } from '#lib/session/test/transport.js';
import type { ManagementOperation } from '#lib/management/requirements.js';
import { eventually } from '#test/eventually.js';
import {
  clickButton,
  findButton,
  findControl,
  mountWithState,
  reportedError,
  setFieldValue,
  submitForm
} from '#test/mount.js';
import TemplatesPage from './TemplatesPage.svelte';
import { routeTemplate } from '#lib/features/routes/test/fixtures.js';

it('requires confirmation before publishing template placements and displays skipped reasons', async () => {
  const apply = vi.fn<(request: Request) => void>();
  serve(
    routes({
      'GET /api/v1/route-templates': {
        items: [routeTemplate({ name: 'generated', auto_publish: true })],
        next_cursor: null
      },
      'POST /api/v1/route-templates/template/apply': (request) => {
        apply(request);
        return {
          results: [
            {
              template_id: 'template',
              provider_id: 'provider',
              provider_model_id: 'model',
              upstream_model: 'unpriced-model',
              route_slug: 'generated-route',
              draft_id: null,
              outcome: 'skipped',
              reason: 'No active price'
            }
          ],
          runtime_generation: null
        };
      }
    }),
    ['read', 'configure']
  );
  const { target } = mountWithState(TemplatesPage);
  const button = (label: string) => findButton(target, label);
  await eventually(() => expect(button('Apply template')).toBeDefined());
  clickButton(target, 'Apply template');
  expect(apply).not.toHaveBeenCalled();
  expect(target.textContent).toContain('publish generated routes immediately');
  clickButton(target, 'Confirm apply template');
  await eventually(() => expect(target.textContent).toContain('No active price'));
  expect(apply.mock.calls[0][0].headers.get('Idempotency-Key')).toBeTruthy();
  expect(apply.mock.calls[0][0].headers.get('If-Match')).toBe('"version"');
  expect(target.textContent).toContain('Skipped');
});

it.each(['draft', 'conflict', 'project'] as const)(
  'preserves template %s ownership across refreshes',
  async (check) => {
    const value = routeTemplate({ etag: 'before', name: 'original', project_id: 'project' });
    const detail = vi.fn(() => json(value));
    const writes = vi.fn<(request: Request) => void>();
    serve(
      routes({
        ...managerMembership,
        'GET /api/v1/route-templates': { items: [value] },
        'GET /api/v1/route-templates/template': () => detail(),
        'PUT /api/v1/route-templates/template': (request) => {
          writes(request);
          return problem(412, 'Changed elsewhere', 'https://openllmproxy.dev/problems/etag_mismatch');
        }
      }),
      ['read', 'configure']
    );
    const { target, client } = mountWithState(TemplatesPage);
    const button = (name: string) => findButton(target, name);
    await eventually(() => expect(button('Inspect and edit')).toBeDefined());
    clickButton(target, 'Inspect and edit');
    await eventually(() => expect((target.querySelector('form input') as HTMLInputElement)?.value).toBe('original'));
    if (check === 'project') {
      expect(target.querySelector<HTMLSelectElement>('form select')?.disabled).toBe(true);
      clickButton(target, 'New template');
      expect(target.querySelector<HTMLSelectElement>('form select')?.disabled).toBe(false);
      return;
    }
    const name = target.querySelector('form input') as HTMLInputElement;
    setFieldValue(name, 'my-draft');
    detail.mockImplementation(() => json({ ...value, name: 'remote', etag: 'remote' }));
    if (check === 'draft') {
      await client.invalidateQueries({ queryKey: routeKeys.template(value.id) });
    }
    flushSync();
    expect((target.querySelector('form input') as HTMLInputElement).value).toBe('my-draft');
    submitForm(target);
    await eventually(() => expect(writes).toHaveBeenCalledOnce());
    expect(writes.mock.calls[0][0].headers.get('If-Match')).toBe('"before"');
    await eventually(() => expect(target.textContent).toContain('Changed elsewhere'));
    await eventually(() => expect(button('Reload')?.disabled).toBe(false));
    expect((target.querySelector('form input') as HTMLInputElement).value).toBe('my-draft');
    clickButton(target, 'Reload');
    expect((target.querySelector('form input') as HTMLInputElement).value).toBe('remote');
  }
);

it.each([false, true])(
  'refreshes recently cached route listings after template Apply with auto_publish %s',
  async (publish) => {
    const applied = vi.fn();
    const placed = { id: 'placed', slug: 'generated-route' };
    serve(
      routes({
        'GET /api/v1/routes': () => ({ items: applied.mock.calls.length ? [placed] : [], next_cursor: null }),
        'GET /api/v1/route-drafts': () => ({ items: applied.mock.calls.length ? [placed] : [], next_cursor: null }),
        'GET /api/v1/route-templates': { items: [routeTemplate({ name: 'Template', auto_publish: publish })] },
        'POST /api/v1/route-templates/template/apply': () => {
          applied();
          return { results: [], runtime_generation: null };
        }
      }),
      ['read', 'configure']
    );
    const { target, client } = mountWithState(TemplatesPage);
    const fetchListing = () =>
      publish
        ? client.fetchQuery({ queryKey: routeKeys.page(), queryFn: () => listRoutePage(), staleTime: 60000 })
        : client.fetchQuery({ queryKey: routeKeys.draftPage(), queryFn: () => listRouteDraftPage(), staleTime: 60000 });
    expect((await fetchListing()).items).toEqual([]);
    const button = (label: string) => findButton(target, label);
    await eventually(() => expect(button('Apply template')).toBeDefined());
    clickButton(target, 'Apply template');
    clickButton(target, 'Confirm apply template');
    await eventually(() => expect(applied).toHaveBeenCalledOnce());
    await eventually(() => expect(button('Apply template')?.disabled).toBe(false));
    expect((await fetchListing()).items).toEqual([placed]);
  }
);

const storedTemplate = routeTemplate();

it('requires a fresh confirmation when the template changes from draft-only to publish', async () => {
  const apply = vi.fn((request: Request) => {
    expect(request.headers.get('If-Match')).toBe('"new-version"');
    return json({ results: [], runtime_generation: null });
  });
  const published = { ...storedTemplate, etag: 'new-version', auto_publish: true };
  const templates = vi.fn(() => json({ items: [storedTemplate] }));
  serve(
    routes({
      'GET /api/v1/route-templates': () => templates(),
      'POST /api/v1/route-templates/template/apply': (request) => apply(request)
    }),
    ['read', 'configure']
  );
  const { target, client } = mountWithState(TemplatesPage);
  const button = (label: string) => findButton(target, label);
  await eventually(() => expect(button('Apply template')).toBeDefined());
  clickButton(target, 'Apply template');
  expect(target.textContent).toContain('create route drafts');

  templates.mockImplementation(() => json({ items: [published] }));
  await client.invalidateQueries({ queryKey: routeKeys.templates() });
  await eventually(() => expect(button('Confirm apply template')).toBeUndefined());
  expect(apply).not.toHaveBeenCalled();

  clickButton(target, 'Apply template');
  expect(target.textContent).toContain('publish generated routes immediately');
  clickButton(target, 'Confirm apply template');
  await eventually(() => expect(apply).toHaveBeenCalledOnce());
});

it('refreshes the template after a stale Apply is rejected', async () => {
  const apply = vi.fn((request: Request) =>
    request.headers.get('If-Match') === '"version"'
      ? problem(412, 'Changed elsewhere', 'https://openllmproxy.dev/problems/etag_mismatch')
      : json({ results: [], runtime_generation: null })
  );
  serve(
    routes({
      'GET /api/v1/route-templates': () => ({
        items: [
          apply.mock.calls.length ? { ...storedTemplate, etag: 'new-version', auto_publish: true } : storedTemplate
        ]
      }),
      'POST /api/v1/route-templates/template/apply': (request) => apply(request)
    }),
    ['read', 'configure']
  );
  const { target } = mountWithState(TemplatesPage);
  const button = (label: string) => findButton(target, label);
  await eventually(() => expect(button('Apply template')).toBeDefined());
  clickButton(target, 'Apply template');
  clickButton(target, 'Confirm apply template');
  await eventually(() => {
    expect(button('Confirm apply template')).toBeUndefined();
    expect(button('Apply template')?.disabled).toBe(false);
  });
  clickButton(target, 'Apply template');
  await eventually(() => expect(target.textContent).toContain('publish generated routes immediately'));
  clickButton(target, 'Confirm apply template');
  await eventually(() => expect(apply).toHaveBeenCalledTimes(2));
  expect(apply.mock.calls[1][0].headers.get('If-Match')).toBe('"new-version"');
});

function mountTemplates(operations: ManagementOperation[]) {
  serve(
    routes({
      'GET /api/v1/route-templates': { items: [storedTemplate] },
      'GET /api/v1/route-templates/template': storedTemplate
    }),
    operations
  );
  const { target } = mountWithState(TemplatesPage);
  const button = (name: string) => findButton(target, name);
  return { target, button };
}

it('offers read-only members inspection but no template create or edit controls', async () => {
  const { target, button } = mountTemplates(['read']);
  await eventually(() => expect(button('Inspect')).toBeDefined());

  expect(button('New template')).toBeUndefined();
  expect(button('Inspect and edit')).toBeUndefined();
  clickButton(target, 'Inspect');
  await eventually(() => expect(target.textContent).toContain('{model}'));
  expect(target.textContent).toContain('60000 ms');
  expect(target.textContent).toContain('Inherit');
  expect(target.textContent).toContain('Recorded placements');
  expect(button('Save template')).toBeUndefined();
  expect(target.querySelector('form')).toBeNull();
});

it('keeps an edited template draft when the operator declines to discard it', async () => {
  const decline = vi.fn(() => false);
  vi.stubGlobal('confirm', decline);
  const { target, button } = mountTemplates(['read', 'configure']);
  await eventually(() => expect(button('Inspect and edit')).toBeDefined());
  clickButton(target, 'Inspect and edit');
  await eventually(() => expect((target.querySelector('form input') as HTMLInputElement)?.value).toBe('stored'));
  const name = () => target.querySelector('form input') as HTMLInputElement;
  setFieldValue(name(), 'my-draft');

  clickButton(target, 'New template');

  expect(decline).toHaveBeenCalledOnce();
  expect(name().value).toBe('my-draft');
});

it('reports a refused template at the field that holds the problem', async () => {
  const writes = vi.fn();
  serve(
    routes({
      'GET /api/v1/route-templates': { items: [storedTemplate] },
      'GET /api/v1/route-templates/template': storedTemplate,
      'PUT /api/v1/route-templates/template': () => {
        writes();
        return json(
          {
            title: 'Validation failed',
            status: 422,
            errors: { slug_pattern: [{ code: 'invalid', message: 'Include {model}.' }] }
          },
          422
        );
      }
    }),
    ['read', 'configure']
  );
  const { target } = mountWithState(TemplatesPage, {}, { attach: true });
  const button = (name: string) => findButton(target, name);
  await eventually(() => expect(button('Inspect and edit')).toBeDefined());
  clickButton(target, 'Inspect and edit');
  const control = (selector: string) => target.querySelector<HTMLInputElement>(`form ${selector}`)!;
  await eventually(() => expect(control('input')?.value).toBe('stored'));
  const policy = control('textarea');
  const slug = findControl(target, 'Route slug pattern');

  setFieldValue(policy, '[1]');
  submitForm(target);
  await eventually(() => expect(document.activeElement).toBe(policy));
  expect(reportedError(policy)).toBe('Routing policy must be a JSON object');
  expect(writes).not.toHaveBeenCalled();

  setFieldValue(policy, '');
  submitForm(target);
  await eventually(() => expect(document.activeElement).toBe(slug));
  expect(reportedError(slug)).toBe('Include {model}.');
  expect(reportedError(policy)).toBeUndefined();
  expect(target.querySelector('form [role="alert"]')).toBeNull();
});
