import type { Project, ProjectMember } from '../api';

export function project(overrides: Partial<Project> = {}): Project {
  return {
    id: 'project-id',
    name: 'Project',
    etag: '018f1234-5678-7abc-8def-0123456789ab',
    created_at: '2026-01-01T00:00:00Z',
    updated_at: '2026-01-01T00:00:00Z',
    created_by: 'owner-id',
    created_by_email: 'owner@example.test',
    member_count: 1,
    ...overrides
  };
}

export function projectMember(overrides: Partial<ProjectMember> = {}): ProjectMember {
  return {
    user_id: 'member-id',
    email: 'member@example.test',
    display_name: 'Member',
    role: 'developer',
    project_role: 'manager',
    active: true,
    added_by: 'owner-id',
    added_by_email: 'owner@example.test',
    created_at: '2026-01-01T00:00:00Z',
    ...overrides
  };
}
