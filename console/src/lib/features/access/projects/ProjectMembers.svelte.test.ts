import { expect, it, vi } from 'vitest';
import { confirmAction } from '#lib/components/confirm.js';
import { routes, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { clickButton, findButton, mountWithState } from '#test/mount.js';
import type { Project, ProjectMember } from '#lib/domain/projects/api.js';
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
