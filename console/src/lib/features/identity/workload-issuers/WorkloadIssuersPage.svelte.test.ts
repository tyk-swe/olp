import { expect, it, vi } from 'vitest';
import { routes, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { findButton, findControl, mountWithState, reportedError, setFieldValue, submitForm } from '#test/mount.js';
import WorkloadIssuersPage from './WorkloadIssuersPage.svelte';
import { invalidRequest } from '../test/fixtures';

it('reports a refused issuer inside the editor', async () => {
  const created = vi.fn();
  serve(
    routes({
      'GET /api/v1/workload-issuers': { items: [], next_cursor: null },
      'POST /api/v1/workload-issuers': async (request) => {
        created(await request.json());
        return invalidRequest({ issuer: 'Use secure identity endpoint URLs.' }, 'Use secure identity endpoint URLs.');
      }
    }),
    ['access']
  );
  const { target } = mountWithState(WorkloadIssuersPage, {}, { attach: true });
  const open = await eventually(() => {
    const button = findButton(target, 'New issuer');
    expect(button).toBeDefined();
    return button!;
  });
  open.click();
  const lifetime = await eventually(() => findControl(document.body, 'Maximum token lifetime (seconds)'));
  const algorithm = document.body.querySelector<HTMLInputElement>('input[value="RS256"]')!;
  const mappings = document.body.querySelector<HTMLTextAreaElement>('textarea[rows="17"]')!;
  const validMappings = mappings.value;
  algorithm.click();
  setFieldValue(lifetime, '10');
  setFieldValue(mappings, '[]');

  submitForm(document.body);
  await eventually(() => expect(document.activeElement).toBe(algorithm));
  expect(reportedError(algorithm)).toBe('Choose a signature algorithm.');
  expect(reportedError(lifetime)).toBe('Enter a lifetime from 60 to 86400 seconds.');
  expect(reportedError(mappings)).toBe('Provide one to 32 claim mappings.');
  expect(created).not.toHaveBeenCalled();

  algorithm.click();
  setFieldValue(lifetime, '3600');
  setFieldValue(mappings, validMappings);
  setFieldValue(
    findControl(document.body, 'Accepted audiences', HTMLTextAreaElement),
    'urn:service,alerts\r\nother\r\n'
  );
  setFieldValue(
    findControl(document.body, 'Disabled signing key IDs (one per line)', HTMLTextAreaElement),
    'old signing,key\r\n'
  );
  submitForm(document.body);

  const refusal = await eventually(() => {
    const alert = document.body.querySelector('form [role="alert"]');
    expect(alert).not.toBeNull();
    return alert!;
  });
  expect(refusal.textContent).toContain('Use secure identity endpoint URLs.');
  await eventually(() => expect(document.activeElement).toBe(refusal));
  expect(document.body.querySelectorAll('[role="alert"]')).toHaveLength(1);
  expect(reportedError(lifetime)).toBeUndefined();
  expect(created).toHaveBeenCalledWith(
    expect.objectContaining({ audiences: ['urn:service,alerts', 'other'], disabled_key_ids: ['old signing,key'] })
  );
});

it('authors workload claim mappings with structured cards while preserving extra JSON keys', async () => {
  const saved = vi.fn();
  const existingIssuer = {
    id: 'issuer-1',
    name: 'GitHub Actions',
    issuer: 'https://token.actions.githubusercontent.com',
    jwks_url: 'https://token.actions.githubusercontent.com/.well-known/jwks',
    enabled: true,
    audiences: ['https://olp.example.test'],
    algorithms: ['RS256'],
    max_lifetime_seconds: 3600,
    disabled_key_ids: [],
    etag: 'etag-1',
    mappings: [
      {
        name: 'ci-runner',
        match: { '/repository': 'acme/app' },
        project_id: '11111111-1111-1111-1111-111111111111',
        limit_template: 'worker',
        route_groups: ['generation'],
        scopes: ['inference'],
        allow_provider_state: false,
        end_user_claim: '/actor',
        allowed_toolsets: ['search'],
        allowed_agents: ['agent-1'],
        agent_principal: true
      }
    ]
  };
  serve(
    routes({
      'GET /api/v1/workload-issuers': { items: [existingIssuer], next_cursor: null },
      'PUT /api/v1/workload-issuers/issuer-1': async (request) => {
        const body = await request.json();
        saved(body);
        return { ...existingIssuer, ...body, etag: 'etag-2' };
      }
    }),
    ['access']
  );

  const { target } = mountWithState(WorkloadIssuersPage, {}, { attach: true });
  const editButton = await eventually(() => {
    const button = target.querySelector<HTMLButtonElement>('button[aria-label="Edit GitHub Actions"]');
    expect(button).not.toBeNull();
    return button!;
  });
  editButton.click();

  const ruleName = await eventually(() => findControl(document.body, 'Rule name', HTMLInputElement));
  expect(ruleName.value).toBe('ci-runner');
  setFieldValue(ruleName, 'ci-deploy');

  const routeGroups = findControl(document.body, 'Route groups', HTMLInputElement);
  setFieldValue(routeGroups, 'generation, embeddings');

  const toolsScope = findControl(document.body, 'Tools', HTMLInputElement);
  toolsScope.click();

  const addMatch = findButton(document.body, 'Add claim match')!;
  addMatch.click();
  const pointer2 = await eventually(() => findControl(document.body, 'Rule 1 claim pointer 2', HTMLInputElement));
  const value2 = findControl(document.body, 'Rule 1 expected value 2', HTMLInputElement);
  setFieldValue(pointer2, '/ref');
  setFieldValue(value2, 'refs/heads/main');

  const addMapping = [...document.body.querySelectorAll<HTMLButtonElement>('button')].find((button) =>
    button.textContent?.includes('Add mapping')
  )!;
  addMapping.click();

  const moveRule2Up = await eventually(() => {
    const button = findButton(document.body, 'Move up for rule 2');
    expect(button).toBeDefined();
    return button!;
  });
  expect(moveRule2Up.getAttribute('aria-label')).toBeNull();
  expect(moveRule2Up.textContent?.trim().startsWith('Move up')).toBe(true);
  const moveRule1Down = findButton(document.body, 'Move down for rule 1');
  expect(moveRule1Down).toBeDefined();
  expect(moveRule1Down!.getAttribute('aria-label')).toBeNull();
  expect(moveRule1Down!.textContent?.trim().startsWith('Move down')).toBe(true);
  moveRule2Up.click();

  const jsonTextarea = document.body.querySelector<HTMLTextAreaElement>('textarea[rows="17"]')!;
  const syncedAfterReorder = await eventually(() => {
    const parsed = JSON.parse(jsonTextarea.value);
    expect(parsed).toHaveLength(2);
    expect(parsed[0].name).toBe('rule-2');
    return parsed;
  });
  expect(syncedAfterReorder[1]).toEqual(
    expect.objectContaining({
      name: 'ci-deploy',
      match: { '/repository': 'acme/app', '/ref': 'refs/heads/main' },
      route_groups: ['generation', 'embeddings'],
      scopes: ['inference', 'tools'],
      end_user_claim: '/actor',
      allowed_toolsets: ['search'],
      allowed_agents: ['agent-1'],
      agent_principal: true
    })
  );

  // Invalid JSON pauses structured cards with a recovery hint
  setFieldValue(jsonTextarea, '{broken');
  await eventually(() =>
    expect(document.body.textContent).toContain('Fix the JSON in Edit as JSON to resume editing fields here.')
  );

  // Restoring valid JSON resumes structured editing and allows saving
  setFieldValue(jsonTextarea, JSON.stringify(syncedAfterReorder, null, 2));
  await eventually(() => expect(document.body.querySelectorAll('article.rule-card')).toHaveLength(2));

  submitForm(document.body);
  await eventually(() =>
    expect(saved).toHaveBeenCalledExactlyOnceWith(expect.objectContaining({ mappings: syncedAfterReorder }))
  );
});

it('loads project limit templates for workload mapping rules when a project ID is present', async () => {
  const projectId = '11111111-1111-1111-1111-111111111111';
  const fetchedTemplates = vi.fn();
  const existingIssuer = {
    id: 'issuer-2',
    name: 'CI Issuer',
    issuer: 'https://token.actions.githubusercontent.com',
    jwks_url: 'https://token.actions.githubusercontent.com/.well-known/jwks',
    enabled: true,
    audiences: ['https://olp.example.test'],
    algorithms: ['RS256'],
    max_lifetime_seconds: 3600,
    disabled_key_ids: [],
    etag: 'etag-1',
    mappings: [
      {
        name: 'ci-runner',
        match: { '/repository': 'acme/app' },
        project_id: projectId,
        limit_template: 'worker',
        route_groups: ['generation'],
        scopes: ['inference'],
        allow_provider_state: false
      }
    ]
  };
  serve(
    routes({
      'GET /api/v1/workload-issuers': { items: [existingIssuer], next_cursor: null },
      [`GET /api/v1/projects/${projectId}/limit-templates`]: () => {
        fetchedTemplates();
        return { templates: { worker: {}, 'ci-burst': {} }, etag: 'tmpl-1' };
      }
    }),
    ['read', 'access']
  );

  const { target } = mountWithState(WorkloadIssuersPage, {}, { attach: true });
  const editButton = await eventually(() => {
    const button = target.querySelector<HTMLButtonElement>('button[aria-label="Edit CI Issuer"]');
    expect(button).not.toBeNull();
    return button!;
  });
  editButton.click();

  const templateInput = await eventually(() => {
    const input = findControl(document.body, 'Limit template', HTMLInputElement);
    expect(input.getAttribute('role')).toBe('combobox');
    return input;
  });
  templateInput.focus();

  const burstOption = await eventually(() => {
    const option = [...document.body.querySelectorAll<HTMLLIElement>('[role="option"]')].find(
      (el) => el.textContent?.trim() === 'ci-burst'
    );
    expect(option).toBeDefined();
    return option!;
  });
  expect(fetchedTemplates).toHaveBeenCalled();
  burstOption.click();

  const jsonTextarea = document.body.querySelector<HTMLTextAreaElement>('textarea[rows="17"]')!;
  await eventually(() => expect(JSON.parse(jsonTextarea.value)[0].limit_template).toBe('ci-burst'));

  // Clearing project_id falls back to a plain manual text input.
  const projectInput = findControl(document.body, 'Project ID', HTMLInputElement);
  setFieldValue(projectInput, '');
  await eventually(() => {
    const fallback = findControl(document.body, 'Limit template', HTMLInputElement);
    expect(fallback.getAttribute('role')).toBeNull();
  });
});
