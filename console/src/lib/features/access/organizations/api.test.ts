import { describe, expect, it } from 'vitest';
import { routes, serve } from '#lib/session/test/transport.js';
import { organization } from '#lib/domain/organizations/test/fixtures.js';
import { project, projectMember } from '#lib/domain/projects/test/fixtures.js';
import {
  createOrganization,
  createOrganizationProject,
  putOrganizationMember,
  putProjectMember,
  removeOrganizationMember,
  removeProjectMember,
  renameOrganization,
  renameProject
} from './api';

const org = organization();
const proj = project({ organization_id: org.id });
const member = projectMember();
const updatedProjectMember = { ...member, project_role: 'manager' };
const organizationPath = `/api/v1/organizations/${org.id}`;
const projectPath = `${organizationPath}/projects/${proj.id}`;
const idempotent = { 'Idempotency-Key': 'create-request' };
const organizationRevision = { 'If-Match': `"${org.etag}"` };
const projectRevision = { 'If-Match': `"${proj.etag}"` };

function write(reply: unknown, headers: Record<string, string>, body?: object) {
  return async (request: Request) => {
    for (const [header, value] of Object.entries(headers)) expect(request.headers.get(header)).toBe(value);
    if (body) expect(await request.json()).toEqual(body);
    return reply;
  };
}

describe('organization API', () => {
  it('creates organizations and their projects with idempotency keys', async () => {
    serve(
      routes({
        'POST /api/v1/organizations': write(org, idempotent, { name: org.name }),
        [`POST ${organizationPath}/projects`]: write(proj, idempotent, { name: proj.name })
      }),
      ['configure']
    );

    await expect(createOrganization(org.name, 'create-request')).resolves.toEqual(org);
    await expect(createOrganizationProject(org.id, proj.name, 'create-request')).resolves.toEqual(proj);
  });

  it('renames organizations and projects against the displayed revision', async () => {
    serve(
      routes({
        [`PATCH ${organizationPath}`]: write(org, organizationRevision, { name: 'New name' }),
        [`PATCH ${projectPath}`]: write(proj, projectRevision, { name: 'New name' })
      }),
      ['configure']
    );

    await expect(renameOrganization(org.id, 'New name', org.etag)).resolves.toEqual(org);
    await expect(renameProject(org.id, proj.id, 'New name', proj.etag)).resolves.toEqual(proj);
  });

  it('adds and removes organization and project members with the owning revision', async () => {
    serve(
      routes({
        [`PUT ${organizationPath}/members/${member.user_id}`]: write({}, organizationRevision, { role: 'manager' }),
        [`PUT ${projectPath}/members/${member.user_id}`]: write(updatedProjectMember, projectRevision, {
          role: 'manager'
        }),
        [`DELETE ${organizationPath}/members/${member.user_id}`]: write(undefined, organizationRevision),
        [`DELETE ${projectPath}/members/${member.user_id}`]: write(undefined, projectRevision)
      }),
      ['configure']
    );

    await putOrganizationMember(org.id, member.user_id, 'manager', org.etag);
    await expect(putProjectMember(org.id, proj.id, member.user_id, 'manager', proj.etag)).resolves.toEqual(
      updatedProjectMember
    );
    await removeOrganizationMember(org.id, member.user_id, org.etag);
    await removeProjectMember(org.id, proj.id, member.user_id, proj.etag);
  });
});
