import { expect, it, vi } from 'vitest';
import { confirmAction } from '#lib/components/confirm.js';
import { problem, routes, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { clickButton, findButton, findControl, mountWithState, setFieldValue, submitForm } from '#test/mount.js';
import type { Project, ProjectMember } from '#lib/domain/projects/api.js';
import { userKeys, type User } from '#lib/domain/users/api.js';
import ProjectMembers from './ProjectMembers.svelte';

vi.mock('#lib/components/confirm.js', () => ({ confirmAction: vi.fn() }));

const project: Project = {
  id: 'proj-1',
  name: 'Core',
  etag: '"p-1"',
  created_at: '2026-01-01T00:00:00Z',
  created_by: 'owner-1',
  created_by_email: 'owner@example.com',
  member_count: 1,
  updated_at: '2026-01-01T00:00:00Z'
};

const member: ProjectMember = {
  user_id: 'user-1',
  display_name: 'Ada Lovelace',
  email: 'ada@example.com',
  role: 'member',
  project_role: 'viewer',
  active: true,
  added_by: 'owner-1',
  added_by_email: 'owner@example.com',
  created_at: '2026-01-01T00:00:00Z'
};

const candidateUser: User = {
  id: 'user-2',
  display_name: 'Grace Hopper',
  email: 'grace@example.com',
  role: 'member',
  access_scope: 'assigned',
  active: true,
  etag: '"u-2"',
  created_at: '2026-01-01T00:00:00Z',
  updated_at: '2026-01-01T00:00:00Z'
};

it('confirms before removing a project member', async () => {
  const removeSpy = vi.fn(() => new Response(null, { status: 204 }));
  serve(
    routes({
      'GET /api/v1/projects/proj-1/members': { items: [member] },
      'GET /api/v1/users': { items: [] },
      'DELETE /api/v1/projects/proj-1/members/user-1': removeSpy
    }),
    ['self']
  );

  const { target } = mountWithState(ProjectMembers, { project }, { attach: true });
  await eventually(() => expect(findButton(target, 'Remove')).toBeDefined());

  vi.mocked(confirmAction).mockResolvedValueOnce(false);
  clickButton(target, 'Remove');
  await eventually(() => expect(confirmAction).toHaveBeenCalledTimes(1));
  expect(confirmAction).toHaveBeenLastCalledWith(
    expect.objectContaining({ title: 'Remove Ada Lovelace?', confirmLabel: 'Remove member', danger: true })
  );
  expect(removeSpy).not.toHaveBeenCalled();

  vi.mocked(confirmAction).mockResolvedValueOnce(true);
  clickButton(target, 'Remove');
  await eventually(() => expect(removeSpy).toHaveBeenCalledTimes(1));
});

it('shows loading state and disables the Person selector while candidate queries are pending', async () => {
  serve(
    routes({
      'GET /api/v1/projects/proj-1/members': { items: [member] },
      'GET /api/v1/users': () => new Promise(() => {})
    }),
    ['self']
  );

  const { target } = mountWithState(ProjectMembers, { project }, { attach: true });
  await eventually(() => expect(findButton(target, 'Remove')).toBeDefined());

  const personSelect = findControl(target, 'Person', HTMLSelectElement);
  expect(personSelect.disabled).toBe(true);
  expect(personSelect.options[0]?.textContent).toBe('Loading people…');
  expect(personSelect.textContent).not.toContain('Everyone is already a member');
  expect(findButton(target, 'Add member')?.disabled).toBe(true);
});

it('shows one QueryError when candidate queries fail and recovers by refetching both on Retry', async () => {
  let membersReachable = false;
  let usersReachable = false;
  let allMembersCalls = 0;
  let usersCalls = 0;

  serve(
    routes({
      'GET /api/v1/projects/proj-1/members': (request) => {
        const isPaged = new URL(request.url).searchParams.get('limit') === '50';
        if (isPaged) return { items: [member] };
        allMembersCalls += 1;
        return membersReachable ? { items: [member] } : problem(503, 'Member roster unavailable');
      },
      'GET /api/v1/users': () => {
        usersCalls += 1;
        return usersReachable ? { items: [candidateUser] } : problem(503, 'Users unavailable');
      }
    }),
    ['self']
  );

  const { target } = mountWithState(ProjectMembers, { project }, { attach: true });
  await eventually(() => expect(target.textContent).toContain('People didn’t load'));

  expect(target.querySelectorAll('.callout[data-tone="danger"], .callout').length).toBe(1);
  const personSelect = findControl(target, 'Person', HTMLSelectElement);
  expect(personSelect.disabled).toBe(true);
  expect(personSelect.options[0]?.textContent).toBe('People unavailable');
  expect(findButton(target, 'Add member')?.disabled).toBe(true);
  expect(findButton(target, 'Retry')).toBeDefined();

  const initialAllMembersCalls = allMembersCalls;
  const initialUsersCalls = usersCalls;
  membersReachable = true;
  usersReachable = true;
  clickButton(target, 'Retry');

  await eventually(() => expect(personSelect.disabled).toBe(false));
  expect(allMembersCalls).toBeGreaterThan(initialAllMembersCalls);
  expect(usersCalls).toBeGreaterThan(initialUsersCalls);
  expect(target.textContent).not.toContain('People didn’t load');
  expect(personSelect.options[0]?.textContent).toBe('Choose someone');
  expect([...personSelect.options].map((option) => option.value)).toContain('user-2');
});

it('disables the Person selector when a background candidate refetch fails', async () => {
  let usersReachable = true;
  serve(
    routes({
      'GET /api/v1/projects/proj-1/members': { items: [member] },
      'GET /api/v1/users': () => (usersReachable ? { items: [candidateUser] } : problem(503, 'Users refresh failed'))
    }),
    ['self']
  );

  const { target, client } = mountWithState(ProjectMembers, { project }, { attach: true });
  const personSelect = findControl(target, 'Person', HTMLSelectElement);
  await eventually(() => expect(personSelect.disabled).toBe(false));

  setFieldValue(personSelect, 'user-2');
  expect(findButton(target, 'Add member')?.disabled).toBe(false);

  usersReachable = false;
  await client.refetchQueries({ queryKey: userKeys.roster });

  await eventually(() => expect(target.textContent).toContain('Users refresh failed'));
  expect(personSelect.disabled).toBe(true);
  expect(findButton(target, 'Add member')?.disabled).toBe(true);
});

it('preserves the selected person when adding a member fails and clears it after succeeding', async () => {
  let allowAdd = false;
  const putSpy = vi.fn(() => (allowAdd ? { ...member, user_id: 'user-2' } : problem(500, 'Could not add member')));

  serve(
    routes({
      'GET /api/v1/projects/proj-1/members': { items: [member] },
      'GET /api/v1/users': { items: [candidateUser] },
      'PUT /api/v1/projects/proj-1/members/user-2': putSpy
    }),
    ['self']
  );

  const { target } = mountWithState(ProjectMembers, { project }, { attach: true });
  const personSelect = findControl(target, 'Person', HTMLSelectElement);
  await eventually(() => expect(personSelect.disabled).toBe(false));

  setFieldValue(personSelect, 'user-2');
  submitForm(target);

  await eventually(() => expect(target.textContent).toContain('Could not add member'));
  expect(putSpy).toHaveBeenCalledTimes(1);
  expect(personSelect.value).toBe('user-2');

  allowAdd = true;
  submitForm(target);

  await eventually(() => expect(putSpy).toHaveBeenCalledTimes(2));
  await eventually(() => expect(personSelect.value).toBe(''));
});

it('reverts the member role selector when updating a role fails', async () => {
  const putSpy = vi.fn(() => problem(500, 'Could not update role'));

  serve(
    routes({
      'GET /api/v1/projects/proj-1/members': { items: [member] },
      'GET /api/v1/users': { items: [] },
      'PUT /api/v1/projects/proj-1/members/user-1': putSpy
    }),
    ['self']
  );

  const { target } = mountWithState(ProjectMembers, { project }, { attach: true });
  await eventually(() => expect(target.querySelector('select[aria-label="Role for ada@example.com"]')).not.toBeNull());

  const roleSelect = target.querySelector<HTMLSelectElement>('select[aria-label="Role for ada@example.com"]')!;
  expect(roleSelect.value).toBe('viewer');

  setFieldValue(roleSelect, 'manager');

  await eventually(() => expect(target.textContent).toContain('Could not update role'));
  expect(putSpy).toHaveBeenCalledTimes(1);
  expect(roleSelect.value).toBe('viewer');
});
