import { describe, expect, it, vi } from 'vitest';
import { json, routes, serve } from '#lib/session/test/transport.js';
import {
  createProject,
  getProjectAttributionBudgets,
  getProjectAttributionPolicy,
  getProjectEndUserPolicy,
  getProjectLimitTemplates,
  putProjectAttributionBudgets,
  putProjectAttributionPolicy,
  putProjectEndUserPolicy,
  putProjectLimitTemplates,
  putProjectMember,
  putProjectRouteGroups,
  removeProjectMember,
  renameProject
} from './api';
import { getProjectRouteGroups } from '#lib/domain/projects/api.js';
import { project as projectFixture, projectMember } from '#lib/domain/projects/test/fixtures.js';

const project = projectFixture();
const member = projectMember();
const projectPath = `/api/v1/projects/${project.id}`;
const policies = [
  {
    name: 'end-user policy',
    path: 'end-user-policy',
    body: { policy: { blocked: ['end-user-digest'] } },
    response: { policy: { blocked: ['end-user-digest'] }, etag: 'policy-version' },
    read: () => getProjectEndUserPolicy(project.id),
    write: () => putProjectEndUserPolicy(project.id, 'policy-version', { blocked: ['end-user-digest'] })
  },
  {
    name: 'attribution policy',
    path: 'attribution-policy',
    body: { policy: { required_attribution_keys: ['team'] } },
    response: { policy: { required_attribution_keys: ['team'] }, etag: 'policy-version' },
    read: () => getProjectAttributionPolicy(project.id),
    write: () => putProjectAttributionPolicy(project.id, 'policy-version', { required_attribution_keys: ['team'] })
  },
  {
    name: 'route groups',
    path: 'route-groups',
    body: { groups: { approved: ['route-a'] } },
    response: { groups: { approved: ['route-a'] }, etag: 'policy-version' },
    read: () => getProjectRouteGroups(project.id),
    write: () => putProjectRouteGroups(project.id, 'policy-version', { approved: ['route-a'] })
  },
  {
    name: 'limit templates',
    path: 'limit-templates',
    body: { templates: { default: {} } },
    response: { templates: { default: {} }, etag: 'policy-version' },
    read: () => getProjectLimitTemplates(project.id),
    write: () => putProjectLimitTemplates(project.id, 'policy-version', { default: {} })
  },
  {
    name: 'attribution budgets',
    path: 'attribution-budgets',
    body: { budgets: { team: { research: { daily_cost_limit: '1.25' } } } },
    response: { budgets: { team: { research: { daily_cost_limit: '1.25' } } }, usage: {}, etag: 'policy-version' },
    read: () => getProjectAttributionBudgets(project.id),
    write: () =>
      putProjectAttributionBudgets(project.id, 'policy-version', { team: { research: { daily_cost_limit: '1.25' } } })
  }
];

describe('project API', () => {
  it('creates projects with the submitted name and idempotency key', async () => {
    serve(
      routes({
        'POST /api/v1/projects': async (request) => {
          expect(request.headers.get('Idempotency-Key')).toBe('create-request');
          expect(await request.json()).toEqual({ name: project.name });
          return json(project, 201);
        }
      }),
      ['configure']
    );

    await expect(createProject(project.name, 'create-request')).resolves.toEqual(project);
  });

  it('quotes the displayed revision when renaming a project or changing its members', async () => {
    const writes = vi.fn();
    const revised = (reply: unknown, body?: object) => async (request: Request) => {
      writes(request);
      expect(request.headers.get('If-Match')).toBe(`"${project.etag}"`);
      if (body) expect(await request.json()).toEqual(body);
      return reply;
    };
    serve(
      routes({
        [`PATCH ${projectPath}`]: revised({ ...project, name: 'Renamed' }, { name: 'Renamed' }),
        [`PUT ${projectPath}/members/${member.user_id}`]: revised(member, { role: 'manager' }),
        [`DELETE ${projectPath}/members/${member.user_id}`]: revised(undefined)
      }),
      ['configure']
    );

    await expect(renameProject(project, 'Renamed')).resolves.toMatchObject({ name: 'Renamed' });
    await expect(putProjectMember(project, member.user_id, 'manager')).resolves.toEqual(member);
    await expect(removeProjectMember(project, member.user_id)).resolves.toBeUndefined();
    expect(writes).toHaveBeenCalledTimes(3);
  });

  it.each(policies)('reads and updates $name with its own revision', async ({ path, body, response, read, write }) => {
    serve(
      routes({
        [`GET ${projectPath}/${path}`]: response,
        [`PUT ${projectPath}/${path}`]: async (request: Request) => {
          expect(request.headers.get('If-Match')).toBe('"policy-version"');
          expect(await request.json()).toEqual(body);
          return response;
        }
      }),
      ['read', 'configure']
    );

    await expect(read()).resolves.toEqual(response);
    await expect(write()).resolves.toEqual(response);
  });
});
