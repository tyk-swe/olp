import { expect, it } from 'vitest';
import { organizationQueries } from '#lib/domain/organizations/queries.js';
import { routes, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { clickButton, mountWithState, setFieldValue } from '#test/mount.js';
import OrganizationsPage from './OrganizationsPage.svelte';
import { organization as organizationFixture } from '#lib/domain/organizations/test/fixtures.js';

const organization = organizationFixture({ project_count: 0 });

it('gives other screens the new name straight after a rename', async () => {
  let current = organization;
  serve(
    routes({
      'PATCH /api/v1/organizations/*': async (request) => {
        const { name } = (await request.json()) as { name: string };
        current = { ...current, name };
        return current;
      },
      'GET /api/v1/organizations': () => ({ items: [current], next_cursor: null }),
      'GET /api/v1/organizations/*/budget': {
        etag: 'budget-version',
        policy: null,
        usage: { daily: { accrued: '0' }, monthly: { accrued: '0' }, unpriced_attempts: 0 }
      }
    }),
    ['read', 'manage_projects', 'manage_organization']
  );
  const { target, client } = mountWithState(
    OrganizationsPage,
    {},
    { attach: true, configureClient: (client) => client.setDefaultOptions({ queries: { staleTime: Infinity } }) }
  );
  const otherScreen = async () => (await client.fetchQuery(organizationQueries.all())).map((item) => item.name);
  expect(await otherScreen()).toEqual(['Operations']);
  const rename = await eventually(() => {
    const input = target.querySelector<HTMLInputElement>('input[placeholder="Operations"]');
    expect(input).not.toBeNull();
    return input!;
  });

  setFieldValue(rename, 'Platform');
  clickButton(target, 'Save name');

  await eventually(() => expect(target.querySelector('option:checked')?.textContent?.trim()).toBe('Platform'));
  expect(await otherScreen()).toEqual(['Platform']);
});

it('clears rename and membership drafts when their scope changes', async () => {
  const second = { ...organization, id: 'other-org', name: 'Finance' };
  const projects = [
    { id: 'project-a', name: 'Project A' },
    { id: 'project-b', name: 'Project B' }
  ];
  serve(
    routes({
      'GET /api/v1/organizations': { items: [organization, second] },
      'GET /api/v1/organizations/*/projects': { items: projects },
      'GET /api/v1/organizations/*/budget': {
        etag: 'budget-version',
        policy: null,
        usage: { daily: { accrued: '0' }, monthly: { accrued: '0' } }
      }
    }),
    ['read', 'manage_projects', 'manage_organization']
  );
  const { target } = mountWithState(OrganizationsPage, {}, { attach: true });
  const input = (selector: string) => target.querySelector<HTMLInputElement>(selector)!;
  const person = (index: number) =>
    [...target.querySelectorAll('label')].filter((label) => label.textContent?.trim() === 'Person')[index]
      ?.control as HTMLInputElement;
  const select = (option: string) => target.querySelector(`option[value="${option}"]`)!.closest('select')!;
  await eventually(() => expect(input('input[placeholder="Project A"]')).not.toBeNull());

  setFieldValue(input('input[placeholder="Project A"]'), 'A draft');
  setFieldValue(person(1), 'person-a');
  setFieldValue(select('project-b'), 'project-b');
  expect(input('input[placeholder="Project B"]').value).toBe('');
  expect(person(1).value).toBe('');

  setFieldValue(input('input[placeholder="Operations"]'), 'Operations draft');
  setFieldValue(person(0), 'person-b');
  setFieldValue(select('other-org'), second.id);
  expect(input('input[placeholder="Finance"]').value).toBe('');
  expect(person(0).value).toBe('');
});
