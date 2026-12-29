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
      'GET /api/v1/project-memberships': { items: [{ id: projectId, name: 'Production Support' }], next_cursor: null },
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
  const projectInput = findControl(document.body, 'Project', HTMLInputElement);
  setFieldValue(projectInput, '');
  await eventually(() => {
    const fallback = findControl(document.body, 'Limit template', HTMLInputElement);
    expect(fallback.getAttribute('role')).toBeNull();
  });
});

it('selects a project, populates limit template and multi-select route groups pickers, and serializes route groups', async () => {
  const projectId = '22222222-2222-2222-2222-222222222222';
  const saved = vi.fn();
  serve(
    routes({
      'GET /api/v1/workload-issuers': { items: [], next_cursor: null },
      'GET /api/v1/project-memberships': {
        items: [{ id: projectId, name: 'Production Customer Support' }],
        next_cursor: null
      },
      [`GET /api/v1/projects/${projectId}/limit-templates`]: {
        templates: { worker: {}, 'ci-burst': {} },
        etag: 'tmpl-1'
      },
      [`GET /api/v1/projects/${projectId}/route-groups`]: {
        groups: { generation: {}, embeddings: {}, rerank: {} },
        etag: 'rg-1'
      },
      'POST /api/v1/workload-issuers': async (request) => {
        const body = await request.json();
        saved(body);
        return { id: 'issuer-new', ...body, etag: 'etag-1' };
      }
    }),
    ['read', 'access']
  );

  const { target } = mountWithState(WorkloadIssuersPage, {}, { attach: true });
  const open = await eventually(() => {
    const button = findButton(target, 'New issuer');
    expect(button).toBeDefined();
    return button!;
  });
  open.click();

  const nameInput = await eventually(() => findControl(document.body, 'Name', HTMLInputElement));
  setFieldValue(nameInput, 'GitHub Actions');
  setFieldValue(
    findControl(document.body, 'Issuer URL', HTMLInputElement),
    'https://token.actions.githubusercontent.com'
  );
  setFieldValue(
    findControl(document.body, 'JWKS URL', HTMLInputElement),
    'https://token.actions.githubusercontent.com/.well-known/jwks'
  );
  setFieldValue(findControl(document.body, 'Accepted audiences', HTMLTextAreaElement), 'https://olp.example.test');

  // Before picking a project, Limit template and Route groups are plain text inputs
  expect(findControl(document.body, 'Limit template', HTMLInputElement).getAttribute('role')).toBeNull();
  expect(findControl(document.body, 'Route groups', HTMLInputElement).getAttribute('role')).toBeNull();

  // Select a project via the searchable Project EntityPicker
  const projectPicker = findControl(document.body, 'Project', HTMLInputElement);
  expect(projectPicker.getAttribute('role')).toBe('combobox');
  projectPicker.focus();

  const projectOption = await eventually(() => {
    const option = [...document.body.querySelectorAll<HTMLLIElement>('[role="option"]')].find((el) =>
      el.textContent?.includes('Production Customer Support')
    );
    expect(option).toBeDefined();
    return option!;
  });
  projectOption.click();

  // Limit template and Route groups immediately switch to searchable EntityPickers for that project
  const limitPicker = await eventually(() => {
    const input = findControl(document.body, 'Limit template', HTMLInputElement);
    expect(input.getAttribute('role')).toBe('combobox');
    return input;
  });
  limitPicker.focus();
  const burstOption = await eventually(() => {
    const option = [...document.body.querySelectorAll<HTMLLIElement>('[role="option"]')].find(
      (el) => el.textContent?.trim() === 'ci-burst'
    );
    expect(option).toBeDefined();
    return option!;
  });
  burstOption.click();

  const routeGroupsPicker = await eventually(() => {
    const input = findControl(document.body, 'Route groups', HTMLInputElement);
    expect(input.getAttribute('role')).toBe('combobox');
    return input;
  });
  routeGroupsPicker.focus();
  const embeddingsOption = await eventually(() => {
    const option = [...document.body.querySelectorAll<HTMLLIElement>('[role="option"]')].find(
      (el) => el.textContent?.trim() === 'embeddings'
    );
    expect(option).toBeDefined();
    return option!;
  });
  embeddingsOption.click();

  submitForm(document.body);
  await eventually(() => expect(saved).toHaveBeenCalledTimes(1));
  expect(saved).toHaveBeenCalledWith(
    expect.objectContaining({
      mappings: [
        expect.objectContaining({
          project_id: projectId,
          limit_template: 'ci-burst',
          route_groups: ['generation', 'embeddings']
        })
      ]
    })
  );
});

it('allows retrying with the same idempotency key or unlocking fields via Edit configuration after a failed save', async () => {
  const attempts: { requestId: string | null; body: { name: string } }[] = [];
  let shouldFail = true;
  serve(
    routes({
      'GET /api/v1/workload-issuers': { items: [], next_cursor: null },
      'POST /api/v1/workload-issuers': async (request) => {
        const body = (await request.json()) as { name: string };
        attempts.push({ requestId: request.headers.get('Idempotency-Key'), body });
        if (shouldFail) {
          return invalidRequest({ issuer: 'Gateway timeout.' }, 'Gateway timeout.');
        }
        return { id: 'issuer-saved', ...body, etag: 'etag-1' };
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

  const nameInput = await eventually(() => findControl(document.body, 'Name', HTMLInputElement));
  setFieldValue(nameInput, 'GitHub Actions');
  setFieldValue(
    findControl(document.body, 'Issuer URL', HTMLInputElement),
    'https://token.actions.githubusercontent.com'
  );
  setFieldValue(
    findControl(document.body, 'JWKS URL', HTMLInputElement),
    'https://token.actions.githubusercontent.com/.well-known/jwks'
  );
  setFieldValue(findControl(document.body, 'Accepted audiences', HTMLTextAreaElement), 'https://olp.example.test');

  submitForm(document.body);

  // Save failure locks fields and offers both Retry save and Edit configuration
  await eventually(() => expect(findButton(document.body, 'Retry save')).toBeDefined());
  const editConfigButton = findButton(document.body, 'Edit configuration');
  expect(editConfigButton).toBeDefined();
  expect(findControl(document.body, 'Name', HTMLInputElement).matches(':disabled')).toBe(true);
  expect(attempts).toHaveLength(1);

  // Immediate Retry save reuses the same Idempotency-Key
  submitForm(document.body);
  await eventually(() => expect(attempts).toHaveLength(2));
  expect(attempts[1]!.requestId).toBe(attempts[0]!.requestId);

  // Clicking Edit configuration unlocks fields with draft values intact and resets the request ID
  findButton(document.body, 'Edit configuration')!.click();
  await eventually(() => {
    const unlockedName = findControl(document.body, 'Name', HTMLInputElement);
    expect(unlockedName.matches(':disabled')).toBe(false);
    expect(unlockedName.value).toBe('GitHub Actions');
  });
  expect(findButton(document.body, 'Edit configuration')).toBeUndefined();
  expect(findButton(document.body, 'Save workload issuer')).toBeDefined();

  // Edit a field and save successfully with a new Idempotency-Key
  shouldFail = false;
  setFieldValue(findControl(document.body, 'Name', HTMLInputElement), 'GitHub Actions Prod');
  submitForm(document.body);

  await eventually(() => expect(attempts).toHaveLength(3));
  expect(attempts[2]!.requestId).not.toBe(attempts[0]!.requestId);
  expect(attempts[2]!.body.name).toBe('GitHub Actions Prod');
});
