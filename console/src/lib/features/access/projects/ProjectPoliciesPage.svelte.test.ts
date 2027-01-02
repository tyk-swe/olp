import type { beforeNavigate } from '$app/navigation';
import { flushSync, onDestroy } from 'svelte';
import { SvelteURL } from 'svelte/reactivity';
import { afterEach, expect, it, vi } from 'vitest';
import { json, problem, routes, serve } from '#lib/session/test/transport.js';
import { unsavedChangesPrompt } from '#lib/editing/unsavedChangesPrompt.svelte.js';
import { eventually } from '#test/eventually.js';
import { clickButton, findControl, mountWithState, setFieldValue } from '#test/mount.js';
import ProjectPoliciesPage from './ProjectPoliciesPage.svelte';

const projectId = '00000000-0000-4000-8000-000000000010';
const baseUrl = `http://localhost/projects/${projectId}`;

type BeforeNavigate = Parameters<Parameters<typeof beforeNavigate>[0]>[0];

const nav = vi.hoisted(() => ({ guards: new Set<(event: BeforeNavigate) => void>() }));

const projectUrl = new SvelteURL(baseUrl);

vi.mock('$app/state', () => ({
  page: {
    get url() {
      return projectUrl;
    }
  }
}));

vi.mock('$app/navigation', () => ({
  goto: vi.fn(async (destination: string) => {
    projectUrl.href = new URL(destination, baseUrl).href;
    flushSync();
  }),
  beforeNavigate: (guard: (event: BeforeNavigate) => void) => {
    nav.guards.add(guard);
    onDestroy(() => nav.guards.delete(guard));
  }
}));

vi.mock('$app/paths', () => ({ resolve: (path: string) => (path.startsWith('/') ? path : `/${path}`) }));

afterEach(() => {
  unsavedChangesPrompt.current?.finish(false);
  nav.guards.clear();
  projectUrl.href = baseUrl;
});

function navigateTo(destination: string): boolean {
  let cancelled = false;
  const from = new URL(projectUrl.href);
  const to = new URL(destination, baseUrl);
  const event = {
    type: 'link',
    shallow: false,
    from: { url: from },
    to: { url: to },
    cancel: () => {
      cancelled = true;
    }
  } as unknown as BeforeNavigate;
  for (const guard of [...nav.guards]) guard(event);
  if (!cancelled) {
    projectUrl.href = to.href;
    flushSync();
  }
  return !cancelled;
}

function projectFixtures(role: 'manager' | 'viewer' = 'manager') {
  return {
    'GET /api/v1/project-memberships': { items: [{ id: projectId, name: 'Atlas', role }] },
    [`GET /api/v1/projects/${projectId}`]: { id: projectId, name: 'Atlas', etag: 'proj-etag' },
    [`GET /api/v1/projects/${projectId}/members`]: { items: [] },
    'GET /api/v1/users': { items: [] },
    [`GET /api/v1/projects/${projectId}/catalog`]: { enabled: false, prices_public: false, etag: 'pub-etag' },
    [`GET /api/v1/projects/${projectId}/route-groups`]: { groups: { chat: ['alpha'] }, etag: 'rg-etag' },
    [`GET /api/v1/projects/${projectId}/end-user-policy`]: { policy: {}, etag: 'eu-etag' },
    [`GET /api/v1/projects/${projectId}/end-users`]: { items: [], next_cursor: null },
    [`GET /api/v1/projects/${projectId}/attribution-policy`]: { policy: {}, etag: 'attr-etag' },
    [`GET /api/v1/projects/${projectId}/budget`]: {
      policy: null,
      etag: 'budget-etag',
      usage: { daily: { accrued: '0' }, weekly: { accrued: '0' }, monthly: { accrued: '0' }, unpriced_attempts: 0 }
    },
    [`GET /api/v1/projects/${projectId}/limit-templates`]: { templates: [], etag: 'tmpl-etag' },
    [`GET /api/v1/projects/${projectId}/attribution-budgets`]: { budgets: [], usage: {}, etag: 'ab-etag' },
    [`GET /api/v1/projects/${projectId}/self-service-keys-policy`]: { policy: null, etag: 'ss-etag' }
  };
}

it('reloads members that did not load and pages through them', async () => {
  const unavailable = 'Members are unavailable.';
  const member = (name: string) => ({
    user_id: name,
    display_name: name,
    email: 'member@example.test',
    project_role: 'viewer'
  });
  let reachable = false;
  serve(
    routes({
      'GET /api/v1/project-memberships': { items: [{ id: projectId, name: 'Atlas', role: 'manager' }] },
      [`GET /api/v1/projects/${projectId}`]: { id: projectId, name: 'Atlas', etag: 'loaded' },
      'GET /api/v1/projects/*': problem(404, 'Not Found'),
      [`GET /api/v1/projects/${projectId}/members`]: (request) => {
        if (!reachable) return json({ title: 'Service Unavailable', status: 503, detail: unavailable }, 503);
        return new URL(request.url).searchParams.get('cursor') === 'second'
          ? { items: [member('Robin Sample')] }
          : { items: [member('Casey Example')], next_cursor: 'second' };
      },
      'GET /api/v1/projects/*/*': problem(404, 'Not Found')
    }),
    ['read', 'manage_projects']
  );
  const { target } = mountWithState(ProjectPoliciesPage, { projectId });
  const members = () => target.querySelector('section[aria-labelledby="project-members"]');

  await eventually(() => expect(members()?.querySelector('[role="alert"]')?.textContent).toContain(unavailable));
  reachable = true;
  clickButton(members()!, 'Try again');
  await eventually(() => expect(members()?.querySelector('tbody')?.textContent).toContain('Casey Example'));

  clickButton(members()!, 'Next');
  await eventually(() => expect(members()?.querySelector('tbody')?.textContent).toContain('Robin Sample'));
  clickButton(members()!, 'Previous');
  await eventually(() => expect(members()?.querySelector('tbody')?.textContent).toContain('Casey Example'));
});

it('mounts only the active tab panels and switches between URL-backed tabs', async () => {
  const requested: string[] = [];
  const handler = routes(projectFixtures('manager'));
  serve(
    (request) => {
      const { pathname } = new URL(request.url);
      if (pathname.startsWith('/api/v1/project') || pathname === '/api/v1/users') requested.push(pathname);
      return handler(request);
    },
    ['read', 'manage_projects', 'configure', 'access']
  );

  const { target } = mountWithState(ProjectPoliciesPage, { projectId });

  await eventually(() => expect(target.querySelector('nav[aria-label="Project sections"]')).not.toBeNull());
  const tabLinks = () => [...target.querySelectorAll<HTMLAnchorElement>('nav[aria-label="Project sections"] a')];
  expect(
    tabLinks().map((a) => [a.textContent?.trim(), a.getAttribute('href'), a.getAttribute('aria-current')])
  ).toEqual([
    ['Members', `/projects/${projectId}`, 'page'],
    ['Models and routes', `/projects/${projectId}?tab=models`, null],
    ['End users', `/projects/${projectId}?tab=end-users`, null],
    ['Spending limits', `/projects/${projectId}?tab=limits`, null],
    ['Personal keys', `/projects/${projectId}?tab=self-service-keys`, null]
  ]);

  await eventually(() =>
    expect(
      target.querySelector('section[aria-labelledby="project-members"] form[aria-label="Add a member"]')
    ).not.toBeNull()
  );
  expect(target.querySelector('section[aria-labelledby="project-access"]')).toBeNull();
  expect(target.querySelector('section[aria-labelledby="project-end-users"]')).toBeNull();
  expect(target.querySelector('section[aria-labelledby="project-limits"]')).toBeNull();
  expect(requested.length).toBeLessThanOrEqual(5);
  expect(requested).not.toContain(`/api/v1/projects/${projectId}/catalog`);
  expect(requested).not.toContain(`/api/v1/projects/${projectId}/route-groups`);
  expect(requested).not.toContain(`/api/v1/projects/${projectId}/end-user-policy`);
  expect(requested).not.toContain(`/api/v1/projects/${projectId}/budget`);

  expect(navigateTo(`/projects/${projectId}?tab=models`)).toBe(true);
  await eventually(() => expect(target.querySelector('section[aria-labelledby="project-access"]')).not.toBeNull());
  expect(target.querySelector('section[aria-labelledby="project-members"]')).toBeNull();
  expect(
    tabLinks()
      .find((a) => a.getAttribute('aria-current') === 'page')
      ?.textContent?.trim()
  ).toBe('Models and routes');

  expect(navigateTo(`/projects/${projectId}?tab=end-users`)).toBe(true);
  await eventually(() => expect(target.querySelector('section[aria-labelledby="project-end-users"]')).not.toBeNull());
  expect(target.querySelector('section[aria-labelledby="project-access"]')).toBeNull();

  expect(navigateTo(`/projects/${projectId}?tab=limits`)).toBe(true);
  await eventually(() => expect(target.querySelector('section[aria-labelledby="project-limits"]')).not.toBeNull());
  expect(target.querySelector('section[aria-labelledby="project-end-users"]')).toBeNull();

  expect(navigateTo(`/projects/${projectId}?tab=unknown`)).toBe(true);
  await eventually(() => expect(target.querySelector('section[aria-labelledby="project-access"]')).not.toBeNull());
  expect(
    tabLinks()
      .find((a) => a.getAttribute('aria-current') === 'page')
      ?.textContent?.trim()
  ).toBe('Models and routes');
});

it('omits Members tab without project detail permission and defaults to Models and routes', async () => {
  const requested: string[] = [];
  const handler = routes(projectFixtures('viewer'));
  serve(
    (request) => {
      const { pathname } = new URL(request.url);
      if (pathname.startsWith('/api/v1/project') || pathname === '/api/v1/users') requested.push(pathname);
      return handler(request);
    },
    ['read']
  );

  projectUrl.href = `${baseUrl}?tab=members`;
  const { target } = mountWithState(ProjectPoliciesPage, { projectId });

  await eventually(() => expect(target.querySelector('section[aria-labelledby="project-access"]')).not.toBeNull());
  const tabLinks = [...target.querySelectorAll<HTMLAnchorElement>('nav[aria-label="Project sections"] a')];
  expect(tabLinks.map((a) => [a.textContent?.trim(), a.getAttribute('href'), a.getAttribute('aria-current')])).toEqual([
    ['Models and routes', `/projects/${projectId}`, 'page'],
    ['End users', `/projects/${projectId}?tab=end-users`, null],
    ['Spending limits', `/projects/${projectId}?tab=limits`, null],
    ['Personal keys', `/projects/${projectId}?tab=self-service-keys`, null]
  ]);
  expect(requested).not.toContain(`/api/v1/projects/${projectId}`);
  expect(requested).not.toContain(`/api/v1/projects/${projectId}/members`);
  expect(requested.length).toBeLessThanOrEqual(3);
});

it('prompts before switching tabs when PublicationPanel, ProjectPolicyEditor, or AggregateBudgetPanel has unsaved edits', async () => {
  serve(routes(projectFixtures('manager')), ['read', 'manage_projects', 'configure', 'access', 'keys']);
  projectUrl.href = `${baseUrl}?tab=models`;
  const { target } = mountWithState(ProjectPoliciesPage, { projectId }, { attach: true });

  // Wait for both PublicationPanel and Route groups ProjectPolicyEditor to load
  const publishCheckbox = await eventually(() => {
    const input = findControl(target, 'Publish project catalog', HTMLInputElement);
    expect(input.disabled).toBe(false);
    return input;
  });
  const routeGroupsField = await eventually(() => findControl(target, 'Member routes', HTMLInputElement));
  const removeRouteChip = await eventually(() => {
    const button = target.querySelector<HTMLButtonElement>('button[aria-label="Remove alpha"]');
    expect(button).not.toBeNull();
    return button!;
  });
  expect(routeGroupsField.getAttribute('role')).toBe('combobox');

  // Dirty PublicationPanel only
  publishCheckbox.click();
  flushSync();

  expect(navigateTo(`/projects/${projectId}?tab=limits`)).toBe(false);
  expect(unsavedChangesPrompt.current?.title).toBe('Discard unsaved changes?');
  unsavedChangesPrompt.current!.finish(false);
  await Promise.resolve();
  expect(unsavedChangesPrompt.current).toBeNull();
  expect(projectUrl.searchParams.get('tab')).toBe('models');

  // Dirty route groups ProjectPolicyEditor too; should still prompt only once
  removeRouteChip.click();
  flushSync();
  expect(navigateTo(`/projects/${projectId}?tab=end-users`)).toBe(false);
  expect(unsavedChangesPrompt.current?.title).toBe('Discard unsaved changes?');
  unsavedChangesPrompt.current!.finish(false);
  await Promise.resolve();
  expect(unsavedChangesPrompt.current).toBeNull();

  // Revert PublicationPanel so only ProjectPolicyEditor is dirty; should still prompt
  publishCheckbox.click();
  flushSync();
  expect(navigateTo(`/projects/${projectId}?tab=end-users`)).toBe(false);
  expect(unsavedChangesPrompt.current?.title).toBe('Discard unsaved changes?');
  unsavedChangesPrompt.current!.finish(false);
  await Promise.resolve();
  expect(unsavedChangesPrompt.current).toBeNull();

  // Clicking the active tab again should not prompt
  expect(navigateTo(`/projects/${projectId}?tab=models`)).toBe(true);
  expect(unsavedChangesPrompt.current).toBeNull();

  // Confirm discarding edits to switch to Spending limits
  expect(navigateTo(`/projects/${projectId}?tab=limits`)).toBe(false);
  expect(unsavedChangesPrompt.current?.title).toBe('Discard unsaved changes?');
  unsavedChangesPrompt.current!.finish(true);
  await eventually(() => expect(projectUrl.searchParams.get('tab')).toBe('limits'));
  expect(unsavedChangesPrompt.current).toBeNull();

  // Dirty AggregateBudgetPanel and verify tab switch prompts and cancels
  const dailyBudget = await eventually(() => findControl(target, 'Daily cost limit (USD)', HTMLInputElement));
  setFieldValue(dailyBudget, '25');
  expect(navigateTo(`/projects/${projectId}`)).toBe(false);
  expect(unsavedChangesPrompt.current?.title).toBe('Discard unsaved changes?');
  unsavedChangesPrompt.current!.finish(false);
  await Promise.resolve();
  expect(unsavedChangesPrompt.current).toBeNull();
  expect(projectUrl.searchParams.get('tab')).toBe('limits');
});

it('keeps Members tab and shows retryable detail error until project detail loads', async () => {
  let detailAvailable = false;
  const fixtures = projectFixtures('manager');
  serve(
    routes({
      ...fixtures,
      [`GET /api/v1/projects/${projectId}`]: () =>
        detailAvailable
          ? fixtures[`GET /api/v1/projects/${projectId}`]
          : json({ title: 'Service Unavailable', status: 503, detail: 'Project metadata unavailable.' }, 503)
    }),
    ['read', 'manage_projects', 'configure', 'access']
  );

  const { target } = mountWithState(ProjectPoliciesPage, { projectId }, { attach: true });

  await eventually(() => {
    const membersSection = target.querySelector('section[aria-labelledby="project-members"]');
    expect(membersSection?.querySelector('[role="alert"]')?.textContent).toContain('Project metadata unavailable.');
  });

  // Members tab stays mounted and active; no silent fallback to Models and routes.
  const tabLinks = [...target.querySelectorAll<HTMLAnchorElement>('nav[aria-label="Project sections"] a')];
  expect(tabLinks.map((a) => [a.textContent?.trim(), a.getAttribute('aria-current')])).toEqual([
    ['Members', 'page'],
    ['Models and routes', null],
    ['End users', null],
    ['Spending limits', null],
    ['Personal keys', null]
  ]);
  expect(target.querySelector('section[aria-labelledby="project-access"]')).toBeNull();
  expect(target.querySelector('button[aria-label="Project actions"]')).toBeNull();

  // Switching to another tab shows a non-blocking banner explaining actions are unavailable.
  expect(navigateTo(`/projects/${projectId}?tab=models`)).toBe(true);
  await eventually(() => expect(target.querySelector('section[aria-labelledby="project-access"]')).not.toBeNull());
  expect(target.querySelector('[role="alert"]')?.textContent).toContain('Project actions are unavailable');

  // Switch back to Members and retry to restore both Members panel and Project actions menu.
  expect(navigateTo(`/projects/${projectId}`)).toBe(true);
  await eventually(() => {
    const membersSection = target.querySelector('section[aria-labelledby="project-members"]');
    expect(membersSection?.querySelector('[role="alert"]')).not.toBeNull();
  });

  detailAvailable = true;
  clickButton(target.querySelector('section[aria-labelledby="project-members"]')!, 'Retry');

  await eventually(() =>
    expect(
      target.querySelector('section[aria-labelledby="project-members"] form[aria-label="Add a member"]')
    ).not.toBeNull()
  );
  expect(target.querySelector('button[aria-label="Project actions"]')).not.toBeNull();
});

it('keeps the default budget group when the personal keys policy is saved', async () => {
  const saved = vi.fn();
  const group = '33333333-3333-4333-8333-333333333333';
  serve(
    routes({
      ...projectFixtures('manager'),
      [`GET /api/v1/projects/${projectId}/self-service-keys-policy`]: {
        policy: { enabled: true, default_budget_group_id: group },
        etag: 'ss-etag'
      },
      [`PUT /api/v1/projects/${projectId}/self-service-keys-policy`]: async (request) => {
        const body = await request.json();
        saved(body);
        return { policy: body.policy, etag: 'ss-etag-2' };
      }
    }),
    ['read', 'manage_projects', 'configure', 'access']
  );

  projectUrl.href = `${baseUrl}?tab=self-service-keys`;
  const { target } = mountWithState(ProjectPoliciesPage, { projectId }, { attach: true });

  await eventually(() => expect(findControl(target, 'Max expiry (days)', HTMLInputElement).disabled).toBe(false));
  setFieldValue(findControl(target, 'Max expiry (days)'), '30');
  clickButton(target, 'Save personal self-service keys policy');

  await eventually(() => expect(saved).toHaveBeenCalledOnce());
  expect(saved.mock.calls[0][0].policy.default_budget_group_id).toBe(group);
});

it('configures and saves project personal self-service API key guardrails', async () => {
  const saved = vi.fn();
  const fixtures = projectFixtures('manager');
  serve(
    routes({
      ...fixtures,
      [`PUT /api/v1/projects/${projectId}/self-service-keys-policy`]: async (request) => {
        const body = await request.json();
        saved(body);
        return { policy: body, etag: 'ss-etag-2' };
      }
    }),
    ['read', 'manage_projects', 'configure', 'access']
  );

  projectUrl.href = `${baseUrl}?tab=self-service-keys`;
  const { target } = mountWithState(ProjectPoliciesPage, { projectId }, { attach: true });

  const enableCheckbox = await eventually(() => {
    const input = findControl(target, 'Enable personal self-service API keys', HTMLInputElement);
    expect(input.disabled).toBe(false);
    return input;
  });
  enableCheckbox.click();
  flushSync();

  setFieldValue(findControl(target, 'Max daily cost limit'), '15');
  setFieldValue(findControl(target, 'Max expiry (days)'), '30');
  setFieldValue(findControl(target, 'Max active keys per user'), '2');
  setFieldValue(findControl(target, 'Allowed routes'), 'chat-route');

  clickButton(target, 'Save personal self-service keys policy');
  await eventually(() => expect(saved).toHaveBeenCalledOnce());
  expect(saved.mock.calls[0][0]).toMatchObject({
    policy: {
      enabled: true,
      daily_cost_limit: '15',
      max_expiry_days: 30,
      max_active_keys_per_user: 2,
      allowed_routes: ['chat-route']
    }
  });
});
