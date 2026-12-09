import { describe, expect, it } from 'vitest';
import { json, route, serve } from '#lib/session/test/transport.js';
import { listAllProjectMembers, listProjectMemberships, type Project, type ProjectMember } from './api.js';

const project: Project = {
  id: 'project-id',
  name: 'Project',
  etag: '018f1234-5678-7abc-8def-0123456789ab',
  created_at: '2026-01-01T00:00:00Z',
  updated_at: '2026-01-01T00:00:00Z',
  created_by: 'owner-id',
  created_by_email: 'owner@example.test',
  member_count: 1
};
const member: ProjectMember = {
  user_id: 'member-id',
  email: 'member@example.test',
  display_name: 'Member',
  role: 'developer',
  project_role: 'manager',
  active: true,
  added_by: project.created_by,
  added_by_email: project.created_by_email,
  created_at: project.created_at
};
const projectPath = `/api/v1/projects/${project.id}`;

describe('project reads', () => {
  it('loads project members from their owning project', async () => {
    serve(
      (request) => {
        route(request, 'GET', `${projectPath}/members`);
        expect(new URL(request.url).searchParams.get('limit')).toBe('200');
        return json({ items: [member] });
      },
      ['read']
    );

    await expect(listAllProjectMembers(project.id)).resolves.toEqual([member]);
  });

  it('loads the current principal’s project memberships', async () => {
    const membership = { id: project.id, name: project.name, role: 'manager' };
    serve(
      (request) => {
        route(request, 'GET', '/api/v1/project-memberships');
        return json({ items: [membership] });
      },
      ['read']
    );

    await expect(listProjectMemberships()).resolves.toEqual([membership]);
  });
});
