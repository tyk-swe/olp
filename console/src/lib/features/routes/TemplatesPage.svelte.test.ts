import { routeKeys } from '#lib/domain/routes/routeKeys.js';
import { listRoutePage } from '#lib/domain/routes/api.js';
import { listRouteDraftPage } from './api';
import { expect, it, vi } from 'vitest';
import { flushSync } from 'svelte';
import { json, serve } from '#lib/session/test/transport.js';
import type { ManagementOperation } from '#lib/management/requirements.js';
import { eventually } from '#test/eventually.js';
import {
  findButton,
  mountWithState,
  reportedError,
  setFieldValue,
  submitForm
} from '#test/mount.js';
import TemplatesPage from './TemplatesPage.svelte';

it('requires confirmation before publishing template placements and displays skipped reasons', async () => {
  const apply = vi.fn<(request: Request) => void>();
  serve(
    (request) => {
      const path = new URL(request.url).pathname;
      if (path.endsWith('/apply')) {
        apply(request);
        return json({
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
        });
      }
      if (path === '/api/v1/project-memberships') return json({ items: [] });
      return json({
        items: [
          {
            id: 'template',
            etag: 'version',
            name: 'generated',
            provider_selector: 'vendor:fixture',
            model_filter: '*',
            auto_publish: true
          }
        ],
        next_cursor: null
      });
    },
    ['read', 'configure']
  );
  const { target } = mountWithState(TemplatesPage);
  const button = (label: string) => findButton(target, label);
  await eventually(() => expect(button('Apply template')).toBeDefined());
  button('Apply template')?.click();
  flushSync();
  expect(apply).not.toHaveBeenCalled();
  expect(target.textContent).toContain('publish generated routes immediately');
  button('Confirm apply template')?.click();
  await eventually(() =>
    expect(target.textContent).toContain('No active price')
  );
  expect(apply.mock.calls[0][0].headers.get('Idempotency-Key')).toBeTruthy();
  expect(apply.mock.calls[0][0].headers.get('If-Match')).toBe('"version"');
  expect(target.textContent).toContain('Skipped');
});

it.each(['draft', 'conflict', 'project'] as const)(
  'preserves template %s ownership across refreshes',
  async (check) => {
    const value = {
      id: 'template',
      etag: 'before',
      name: 'original',
      project_id: 'project',
      provider_selector: 'vendor:fixture',
      model_filter: '*',
      slug_pattern: '{model}',
      overall_timeout_ms: 60000,
      max_attempts: 2,
      fidelity: { mode: 'strict' },
      auto_publish: false,
      routes: []
    };
    const detail = vi.fn(() => json(value));
    const writes = vi.fn<(request: Request) => void>();
    serve(
      (request) => {
        const path = new URL(request.url).pathname;
        if (request.method === 'PUT') {
          writes(request);
          return json(
            {
              title: 'Changed elsewhere',
              status: 412,
              type: 'https://openllmproxy.dev/problems/etag_mismatch'
            },
            412
          );
        }
        if (path.endsWith('/project-memberships'))
          return json({
            items: [{ id: 'project', name: 'Project', role: 'manager' }]
          });
        return path.endsWith('/template') ? detail() : json({ items: [value] });
      },
      ['read', 'configure']
    );
    const { target, client } = mountWithState(TemplatesPage);
    const button = (name: string) => findButton(target, name);
    await eventually(() => expect(button('Inspect and edit')).toBeDefined());
    button('Inspect and edit')?.click();
    await eventually(() =>
      expect(
        (target.querySelector('form input') as HTMLInputElement)?.value
      ).toBe('original')
    );
    if (check === 'project') {
      expect(
        target.querySelector<HTMLSelectElement>('form select')?.disabled
      ).toBe(true);
      button('New template')?.click();
      flushSync();
      expect(
        target.querySelector<HTMLSelectElement>('form select')?.disabled
      ).toBe(false);
      return;
    }
    const name = target.querySelector('form input') as HTMLInputElement;
    setFieldValue(name, 'my-draft');
    detail.mockImplementation(() =>
      json({ ...value, name: 'remote', etag: 'remote' })
    );
    if (check === 'draft') {
      await client.invalidateQueries({
        queryKey: routeKeys.template(value.id)
      });
    }
    flushSync();
    expect((target.querySelector('form input') as HTMLInputElement).value).toBe(
      'my-draft'
    );
    target
      .querySelector('form')
      ?.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }));
    await eventually(() => expect(writes).toHaveBeenCalledOnce());
    expect(writes.mock.calls[0][0].headers.get('If-Match')).toBe('"before"');
    await eventually(() =>
      expect(target.textContent).toContain('Changed elsewhere')
    );
    await eventually(() => expect(button('Reload')?.disabled).toBe(false));
    expect((target.querySelector('form input') as HTMLInputElement).value).toBe(
      'my-draft'
    );
    button('Reload')?.click();
    flushSync();
    expect((target.querySelector('form input') as HTMLInputElement).value).toBe(
      'remote'
    );
  }
);

it.each([false, true])(
  'refreshes recently cached route listings after template Apply with auto_publish %s',
  async (publish) => {
    const applied = vi.fn();
    const placed = { id: 'placed', slug: 'generated-route' };
    serve(
      (request) => {
        const path = new URL(request.url).pathname;
        if (path.endsWith('/apply')) {
          applied();
          return json({ results: [], runtime_generation: null });
        }
        if (path === '/api/v1/routes' || path === '/api/v1/route-drafts')
          return json({
            items: applied.mock.calls.length ? [placed] : [],
            next_cursor: null
          });
        if (path === '/api/v1/project-memberships') return json({ items: [] });
        return json({
          items: [
            {
              id: 'template',
              etag: 'version',
              name: 'Template',
              provider_selector: 'vendor:fixture',
              model_filter: '*',
              auto_publish: publish
            }
          ]
        });
      },
      ['read', 'configure']
    );
    const { target, client } = mountWithState(TemplatesPage);
    const fetchListing = () =>
      publish
        ? client.fetchQuery({
            queryKey: routeKeys.page(),
            queryFn: () => listRoutePage(),
            staleTime: 60000
          })
        : client.fetchQuery({
            queryKey: routeKeys.draftPage(),
            queryFn: () => listRouteDraftPage(),
            staleTime: 60000
          });
    expect((await fetchListing()).items).toEqual([]);
    const button = (label: string) => findButton(target, label);
    await eventually(() => expect(button('Apply template')).toBeDefined());
    button('Apply template')?.click();
    flushSync();
    button('Confirm apply template')?.click();
    await eventually(() => expect(applied).toHaveBeenCalledOnce());
    await eventually(() =>
      expect(button('Apply template')?.disabled).toBe(false)
    );
    expect((await fetchListing()).items).toEqual([placed]);
  }
);

const storedTemplate = {
  id: 'template',
  etag: 'version',
  name: 'stored',
  project_id: null,
  provider_selector: 'vendor:fixture',
  model_filter: '*',
  slug_pattern: '{model}',
  overall_timeout_ms: 60000,
  max_attempts: 2,
  fidelity: { mode: 'strict' },
  routing_policy: null,
  auto_publish: false,
  routes: []
};

it('requires a fresh confirmation when the template changes from draft-only to publish', async () => {
  const apply = vi.fn((request: Request) => {
    expect(request.headers.get('If-Match')).toBe('"new-version"');
    return json({ results: [], runtime_generation: null });
  });
  const published = {
    ...storedTemplate,
    etag: 'new-version',
    auto_publish: true
  };
  const templates = vi.fn(() => json({ items: [storedTemplate] }));
  serve(
    (request) => {
      const path = new URL(request.url).pathname;
      if (path.endsWith('/apply')) return apply(request);
      if (path.endsWith('/projects')) return json({ items: [] });
      return templates();
    },
    ['read', 'configure']
  );
  const { target, client } = mountWithState(TemplatesPage);
  const button = (label: string) => findButton(target, label);
  await eventually(() => expect(button('Apply template')).toBeDefined());
  button('Apply template')?.click();
  flushSync();
  expect(target.textContent).toContain('create route drafts');

  templates.mockImplementation(() => json({ items: [published] }));
  await client.invalidateQueries({ queryKey: routeKeys.templates() });
  await eventually(() =>
    expect(button('Confirm apply template')).toBeUndefined()
  );
  expect(apply).not.toHaveBeenCalled();

  button('Apply template')?.click();
  flushSync();
  expect(target.textContent).toContain('publish generated routes immediately');
  button('Confirm apply template')?.click();
  await eventually(() => expect(apply).toHaveBeenCalledOnce());
});

it('refreshes the template after a stale Apply is rejected', async () => {
  const apply = vi.fn((request: Request) =>
    request.headers.get('If-Match') === '"version"'
      ? json(
          {
            type: 'https://openllmproxy.dev/problems/etag_mismatch',
            status: 412,
            title: 'Changed elsewhere'
          },
          412
        )
      : json({ results: [], runtime_generation: null })
  );
  serve(
    (request) => {
      const path = new URL(request.url).pathname;
      if (path.endsWith('/apply')) return apply(request);
      if (path.endsWith('/projects')) return json({ items: [] });
      return json({
        items: [
          apply.mock.calls.length
            ? { ...storedTemplate, etag: 'new-version', auto_publish: true }
            : storedTemplate
        ]
      });
    },
    ['read', 'configure']
  );
  const { target } = mountWithState(TemplatesPage);
  const button = (label: string) => findButton(target, label);
  await eventually(() => expect(button('Apply template')).toBeDefined());
  button('Apply template')?.click();
  flushSync();
  button('Confirm apply template')?.click();
  await eventually(() => {
    expect(button('Confirm apply template')).toBeUndefined();
    expect(button('Apply template')?.disabled).toBe(false);
  });
  button('Apply template')?.click();
  flushSync();
  await eventually(() =>
    expect(target.textContent).toContain('publish generated routes immediately')
  );
  button('Confirm apply template')?.click();
  await eventually(() => expect(apply).toHaveBeenCalledTimes(2));
  expect(apply.mock.calls[1][0].headers.get('If-Match')).toBe('"new-version"');
});

function mountTemplates(operations: ManagementOperation[]) {
  serve((request) => {
    const path = new URL(request.url).pathname;
    if (path === '/api/v1/project-memberships') return json({ items: [] });
    return path.endsWith('/route-templates')
      ? json({ items: [storedTemplate] })
      : json(storedTemplate);
  }, operations);
  const { target } = mountWithState(TemplatesPage);
  const button = (name: string) => findButton(target, name);
  return { target, button };
}

it('offers read-only members inspection but no template create or edit controls', async () => {
  const { target, button } = mountTemplates(['read']);
  await eventually(() => expect(button('Inspect')).toBeDefined());

  expect(button('New template')).toBeUndefined();
  expect(button('Inspect and edit')).toBeUndefined();
  button('Inspect')?.click();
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
  button('Inspect and edit')?.click();
  await eventually(() =>
    expect(
      (target.querySelector('form input') as HTMLInputElement)?.value
    ).toBe('stored')
  );
  const name = () => target.querySelector('form input') as HTMLInputElement;
  name().value = 'my-draft';
  name().dispatchEvent(new Event('input', { bubbles: true }));
  flushSync();

  button('New template')?.click();
  flushSync();

  expect(decline).toHaveBeenCalledOnce();
  expect(name().value).toBe('my-draft');
});

it('reports a refused template at the field that holds the problem', async () => {
  const writes = vi.fn();
  serve(
    (request) => {
      const path = new URL(request.url).pathname;
      if (request.method === 'PUT') {
        writes();
        return json(
          {
            title: 'Validation failed',
            status: 422,
            errors: {
              slug_pattern: [{ code: 'invalid', message: 'Include {model}.' }]
            }
          },
          422
        );
      }
      if (path === '/api/v1/project-memberships') return json({ items: [] });
      return path.endsWith('/route-templates')
        ? json({ items: [storedTemplate] })
        : json(storedTemplate);
    },
    ['read', 'configure']
  );
  const { target } = mountWithState(TemplatesPage, {}, { attach: true });
  const button = (name: string) => findButton(target, name);
  await eventually(() => expect(button('Inspect and edit')).toBeDefined());
  button('Inspect and edit')?.click();
  const control = (selector: string) =>
    target.querySelector<HTMLInputElement>(`form ${selector}`)!;
  await eventually(() => expect(control('input')?.value).toBe('stored'));
  const policy = control('textarea');
  const slug = [...target.querySelectorAll('label')].find(
    (label) => label.textContent?.trim() === 'Route slug pattern'
  )!.control as HTMLInputElement;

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
