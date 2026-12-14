import { projectKeys } from '#lib/domain/projects/api.js';
import { expect, it, vi } from 'vitest';
import { json, routes, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import {
  clickButton as clickTargetButton,
  findButton as findTargetButton,
  findControl,
  mountWithState,
  setFieldValue,
  submitForm
} from '#test/mount.js';
import ProjectAttributionPolicyPanel from './ProjectAttributionPolicyPanel.svelte';
import ProjectLimitTemplatesPanel from './ProjectLimitTemplatesPanel.svelte';
import ProjectRouteGroupsPanel from './ProjectRouteGroupsPanel.svelte';

const projectId = '00000000-0000-4000-8000-000000000010';

function mountPanel(Panel: typeof ProjectRouteGroupsPanel | typeof ProjectLimitTemplatesPanel) {
  return mountWithState(Panel, { projectId }, { attach: true }).target;
}

it('lets a project pin a 32nd label and stops offering another row at the limit', async () => {
  const defaults = Object.fromEntries(Array.from({ length: 31 }, (_, index) => [`key${index}`, 'value']));
  const policy = { required_attribution_keys: ['team'], attribution_defaults: defaults };
  const save = vi.fn<(request: Request) => void>();
  serve(
    routes({
      'GET /api/v1/projects/*/attribution-policy': { etag: 'loaded', policy },
      'PUT /api/v1/projects/*/attribution-policy': (request) => {
        save(request);
        return { etag: 'saved', policy: { ...policy, attribution_defaults: { ...defaults, team: 'billing' } } };
      }
    })
  );
  const { target } = mountWithState(ProjectAttributionPolicyPanel, { projectId }, { attach: true });
  const add = await eventually(() => {
    const button = findTargetButton(target, 'Add pinned label');
    expect(button).toBeDefined();
    return button!;
  });
  expect(add.disabled).toBe(false);
  clickTargetButton(target, 'Add pinned label');
  expect(add.disabled).toBe(true);
  const last = [...target.querySelectorAll('input')].slice(-2);
  setFieldValue(last[0], 'team');
  setFieldValue(last[1], 'billing');
  clickTargetButton(target, 'Save attribution policy');
  await eventually(() => expect(save).toHaveBeenCalledOnce());
  expect(await save.mock.calls[0][0].json()).toEqual({
    policy: { ...policy, attribution_defaults: { ...defaults, team: 'billing' } }
  });
});

it('keeps a conflicting edit until reload and saves with the refreshed etag', async () => {
  const initial = { groups: { chat: ['alpha'] }, etag: 'loaded' };
  const refreshed = { groups: { chat: ['alpha', 'gamma'] }, etag: 'refreshed' };
  const saved = { groups: { chat: ['alpha', 'gamma', 'beta'] }, etag: 'saved' };
  const final = { groups: {}, etag: 'final' };
  const revisions = [initial, refreshed, saved, final];
  const conflict = 'The saved policy changed. Reload it before saving.';
  const write = vi
    .fn<(request: Request) => Response>(() => json(final))
    .mockReturnValueOnce(
      json(
        {
          type: 'https://openllmproxy.dev/problems/etag_mismatch',
          title: 'Precondition Failed',
          status: 412,
          detail: conflict
        },
        412
      )
    )
    .mockReturnValueOnce(json(saved));
  serve(
    routes({
      [`PUT /api/v1/projects/${projectId}/route-groups`]: write,
      [`GET /api/v1/projects/${projectId}/route-groups`]: () => revisions[write.mock.calls.length] ?? final
    })
  );

  const target = mountPanel(ProjectRouteGroupsPanel);
  const memberRoutes = () => findControl(target, 'Member routes', HTMLTextAreaElement);
  const findButton = (label: string) => findTargetButton(target, label);
  const clickButton = (label: string) => clickTargetButton(target, label);
  const saveLabel = 'Save route groups';
  const alert = () => target.querySelector('[role="alert"]');
  const waitForSuccessfulSave = () =>
    eventually(() => {
      expect(findButton(saveLabel)?.disabled).toBe(false);
      expect(alert()).toBeNull();
    });
  const editAndSave = (routes: string) => {
    setFieldValue(memberRoutes(), routes);
    clickButton(saveLabel);
  };

  await eventually(() => expect(memberRoutes().value).toBe('alpha'));
  editAndSave('beta');
  await eventually(() => expect(alert()?.textContent).toBe(conflict));
  expect(memberRoutes().value).toBe('beta');

  clickButton('Reload saved policy');
  await eventually(() => expect(memberRoutes().value).toBe('alpha, gamma'));
  expect(alert()).toBeNull();

  editAndSave('alpha gamma beta');
  await waitForSuccessfulSave();
  expect(memberRoutes().value).toBe('alpha, gamma, beta');
  clickButton('Remove group chat');
  clickButton(saveLabel);
  await waitForSuccessfulSave();

  const submitted = await Promise.all(
    write.mock.calls.map(async ([request]) => [request.headers.get('If-Match'), await request.json()])
  );
  expect(submitted).toEqual([
    ['"loaded"', { groups: { chat: ['beta'] } }],
    ['"refreshed"', { groups: saved.groups }],
    ['"saved"', { groups: final.groups }]
  ]);
});

it('saves edits to the remaining limit template with the loaded etag', async () => {
  const saved = vi.fn<(request: Request) => void>();
  const policy = {
    etag: 'loaded',
    templates: { retired: { requests_per_minute: 5 }, standard: { daily_cost_limit: '2.50', cost_basis: 'charge' } }
  };
  serve(
    routes({
      [`PUT /api/v1/projects/${projectId}/limit-templates`]: (request) => {
        saved(request);
        return policy;
      },
      [`GET /api/v1/projects/${projectId}/limit-templates`]: policy
    })
  );
  const target = mountPanel(ProjectLimitTemplatesPanel);
  await eventually(() => expect(findTargetButton(target, 'Remove template')).toBeDefined());
  clickTargetButton(target, 'Remove template');

  for (const [label, original, edited] of [
    ['Template name', 'standard', ' priority '],
    ['Daily budget (USD)', '2.50', '3.75']
  ] as const) {
    const field = findControl(target, label);
    expect(field.value).toBe(original);
    setFieldValue(field, edited);
  }
  submitForm(target);
  await eventually(() => expect(saved).toHaveBeenCalledOnce());
  const [request] = saved.mock.calls[0];
  expect(request.headers.get('If-Match')).toBe('"loaded"');
  expect(await request.json()).toEqual({
    templates: {
      priority: {
        requests_per_minute: null,
        tokens_per_minute: null,
        max_concurrency: null,
        daily_cost_limit: '3.75',
        weekly_cost_limit: null,
        monthly_cost_limit: null,
        cost_basis: 'charge'
      }
    }
  });
});

it('shows why a policy did not load and loads it on retry', async () => {
  const unavailable = 'Route groups are unavailable.';
  let reachable = false;
  serve(
    routes({
      [`GET /api/v1/projects/${projectId}/route-groups`]: () =>
        reachable
          ? { groups: { chat: ['alpha'] }, etag: 'loaded' }
          : json({ title: 'Service Unavailable', status: 503, detail: unavailable }, 503)
    })
  );
  const { target } = mountWithState(ProjectRouteGroupsPanel, { projectId }, { attach: true });

  await eventually(() => expect(target.querySelector('[role="alert"]')?.textContent).toContain(unavailable));
  expect(target.querySelector('form')).toBeNull();

  reachable = true;
  clickTargetButton(target, 'Retry route groups');
  await eventually(() => expect(target.querySelector('textarea')?.value).toBe('alpha'));
  expect(target.querySelector('[role="alert"]')).toBeNull();
});

it('preserves the unsaved edit after a policy reload fails', async () => {
  let online = true;
  const unavailable = 'Route groups are unavailable.';
  serve(
    routes({
      [`GET /api/v1/projects/${projectId}/route-groups`]: () =>
        online
          ? { groups: { chat: ['alpha'] }, etag: 'loaded' }
          : json({ title: 'Service Unavailable', status: 503, detail: unavailable }, 503)
    })
  );
  const { target, client } = mountWithState(ProjectRouteGroupsPanel, { projectId }, { attach: true });
  const field = () => findControl(target, 'Member routes', HTMLTextAreaElement);
  const alert = () => target.querySelector('[role="alert"]');
  await eventually(() => expect(field().value).toBe('alpha'));
  setFieldValue(field(), 'beta');
  expect(field().value).toBe('beta');

  online = false;
  clickTargetButton(target, 'Reload saved policy');
  await eventually(() => expect(alert()?.textContent).toContain(unavailable));
  expect(field().value).toBe('beta');

  online = true;
  await client.invalidateQueries({ queryKey: projectKeys.routeGroups(projectId) });
  await eventually(() => expect(alert()).toBeNull());
  expect(field().value).toBe('beta');
});
