import { createRawSnippet, flushSync } from 'svelte';
import { beforeEach, expect, it, vi } from 'vitest';
import { confirmAction } from '#lib/components/confirm.js';
import { routes, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { clickButton, findButton, findControl, mountWithState, setFieldValue } from '#test/mount.js';
import { publicationDraft } from './form.js';
import { getRevision, listRevisions, type Publication, type Revision, type RevisionSummary } from './publicationApi.js';
import PublicationEditor from './PublicationEditor.svelte';

vi.mock('#lib/components/confirm.js', () => ({ confirmAction: vi.fn() }));
vi.mock('./publicationApi.js', async (importOriginal) => {
  const actual = await importOriginal<typeof import('./publicationApi.js')>();
  return { ...actual, listRevisions: vi.fn(), getRevision: vi.fn() };
});

const publication: Publication = {
  id: 'pub-1',
  project_id: 'proj-1',
  kind: 'prompt',
  name: 'Support Prompts',
  retired: false,
  revision_id: 'rev-20000000',
  etag: '"pub-1"',
  draft: {
    project_id: 'proj-1',
    name: 'Support Prompts',
    prompt: {
      messages: [
        { role: 'system', content: 'Be helpful and concise.' },
        { role: 'user', content: 'Hello {{name}} from {{team}}' }
      ],
      variable_schema: {
        type: 'object',
        properties: { name: { type: 'string' }, team: { type: 'string' } },
        required: ['name', 'team'],
        additionalProperties: false
      },
      default_parameters: { temperature: 0.4, max_output_tokens: 512 }
    }
  }
};

const revisionSummaries: RevisionSummary[] = [
  {
    id: 'rev-20000000',
    publication_id: 'pub-1',
    digest: 'aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa',
    created_by: 'user-2222',
    created_at: '2026-12-27T08:00:00Z',
    current: true,
    labels: ['staging']
  },
  {
    id: 'rev-10000000',
    publication_id: 'pub-1',
    digest: 'bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb',
    created_by: 'user-1111',
    created_at: '2026-12-26T08:00:00Z',
    current: false,
    labels: ['production']
  }
];

const revisionDetails: Record<string, Revision> = {
  'rev-20000000': {
    id: 'rev-20000000',
    publication_id: 'pub-1',
    project_id: 'proj-1',
    kind: 'prompt',
    digest: 'aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa',
    current: true,
    labels: ['staging'],
    definition: {
      project_id: 'proj-1',
      name: 'Support Prompts',
      prompt: {
        messages: [
          { role: 'system', content: 'Be helpful.' },
          { role: 'user', content: 'Hello {{name}}' }
        ],
        variable_schema: {
          type: 'object',
          properties: { name: { type: 'string' } },
          required: ['name'],
          additionalProperties: false
        },
        default_parameters: { temperature: 0.3, max_output_tokens: 512 }
      }
    }
  },
  'rev-10000000': {
    id: 'rev-10000000',
    publication_id: 'pub-1',
    project_id: 'proj-1',
    kind: 'prompt',
    digest: 'bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb',
    current: false,
    labels: ['production'],
    definition: {
      project_id: 'proj-1',
      name: 'Support Prompts',
      prompt: {
        messages: [
          { role: 'system', content: 'Legacy system instruction.' },
          { role: 'user', content: 'Hi {{name}}' }
        ],
        variable_schema: {
          type: 'object',
          properties: { name: { type: 'string' } },
          required: ['name'],
          additionalProperties: false
        },
        default_parameters: { temperature: 0.1, max_output_tokens: 256 }
      }
    }
  }
};

beforeEach(() => {
  vi.mocked(confirmAction).mockReset();
  vi.mocked(listRevisions).mockReset();
  vi.mocked(getRevision).mockReset();
  vi.mocked(listRevisions).mockResolvedValue(revisionSummaries);
  vi.mocked(getRevision).mockImplementation(async (_kind, _pubId, revId) => revisionDetails[revId]);
});

it('confirms publication retirement via ConfirmDialog without a checkbox gate', async () => {
  const onWrite = vi.fn();
  const status = createRawSnippet(() => ({ render: () => '<span>Active</span>' }));
  const draft = $state(publicationDraft(publication));

  const { target } = mountWithState(
    PublicationEditor,
    {
      kind: 'prompts',
      current: publication,
      busy: false,
      canPrice: false,
      canManage: true,
      canTrust: false,
      unsaved: false,
      inspected: null,
      status,
      projects: [{ id: 'proj-1', name: 'Core' }],
      servers: [],
      draft,
      onWrite,
      onAbandon: vi.fn(),
      onChooseServer: vi.fn(),
      onSavePricing: vi.fn(),
      onAddTool: vi.fn(),
      onInspect: vi.fn()
    },
    { attach: true }
  );

  expect(target.querySelector('input[type="checkbox"]')).toBeNull();
  expect(findButton(target, 'Retire publication')?.disabled).toBe(false);

  vi.mocked(confirmAction).mockResolvedValueOnce(false);
  clickButton(target, 'Retire publication');
  await eventually(() => expect(confirmAction).toHaveBeenCalledTimes(1));
  expect(confirmAction).toHaveBeenLastCalledWith(
    expect.objectContaining({ title: 'Retire Support Prompts?', confirmLabel: 'Retire publication', danger: true })
  );
  expect(onWrite).not.toHaveBeenCalled();

  vi.mocked(confirmAction).mockResolvedValueOnce(true);
  clickButton(target, 'Retire publication');
  await eventually(() => expect(onWrite).toHaveBeenCalledWith('retire'));
});

it('renders an Open in Playground link for prompt publications with prompt and revision params', () => {
  const status = createRawSnippet(() => ({ render: () => '<span>Active</span>' }));
  const draft = $state(publicationDraft(publication));

  const { target } = mountWithState(
    PublicationEditor,
    {
      kind: 'prompts',
      current: publication,
      busy: false,
      canPrice: false,
      canManage: true,
      canTrust: false,
      unsaved: false,
      inspected: null,
      status,
      projects: [{ id: 'proj-1', name: 'Core' }],
      servers: [],
      draft,
      onWrite: vi.fn(),
      onAbandon: vi.fn(),
      onChooseServer: vi.fn(),
      onSavePricing: vi.fn(),
      onAddTool: vi.fn(),
      onInspect: vi.fn()
    },
    { attach: true }
  );

  const link = Array.from(target.querySelectorAll<HTMLAnchorElement>('a')).find((anchor) =>
    anchor.textContent?.includes('Open in Playground')
  );
  expect(link).toBeTruthy();
  expect(link?.getAttribute('href')).toContain('playground?prompt=pub-1&revision=rev-20000000');
});

it('renders revision history with badges and confirms moving production label to another revision', async () => {
  const onWrite = vi.fn();
  const status = createRawSnippet(() => ({ render: () => '<span>Active</span>' }));
  const draft = $state(publicationDraft(publication));

  const { target } = mountWithState(
    PublicationEditor,
    {
      kind: 'prompts',
      current: publication,
      busy: false,
      canPrice: false,
      canManage: true,
      canTrust: false,
      unsaved: false,
      inspected: null,
      status,
      projects: [{ id: 'proj-1', name: 'Core' }],
      servers: [],
      draft,
      onWrite,
      onAbandon: vi.fn(),
      onChooseServer: vi.fn(),
      onSavePricing: vi.fn(),
      onAddTool: vi.fn(),
      onInspect: vi.fn()
    },
    { attach: true }
  );

  await eventually(() => {
    expect(target.querySelectorAll('tbody tr')).toHaveLength(2);
  });

  const firstRow = target.querySelectorAll('tbody tr')[0];
  expect(firstRow.textContent).toContain('rev-2000');
  expect(firstRow.textContent).toContain('user-222');
  expect(firstRow.textContent).toContain('aaaaaaaaaaaa');
  expect(target.textContent).toContain('bbbbbbbbbbbb');
  expect(target.textContent).toContain('current');
  expect(target.textContent).toContain('staging');
  expect(target.textContent).toContain('production');
  expect(findButton(target, 'Inspect revision')).toBeTruthy();
  expect(target.textContent).not.toContain('immutable revision');

  const revisionTrigger = firstRow.querySelector<HTMLButtonElement>('td:first-child button')!;
  flushSync(() => revisionTrigger.click());
  const revisionPopover = firstRow.querySelector<HTMLDivElement>(`#${revisionTrigger.getAttribute('aria-controls')}`)!;
  expect(revisionPopover.textContent).toContain('rev-20000000');

  const setProdButton = findButton(firstRow, 'Set production');
  expect(setProdButton?.disabled).toBe(false);

  vi.mocked(confirmAction).mockResolvedValueOnce(false);
  setProdButton?.click();
  await eventually(() => expect(confirmAction).toHaveBeenCalledTimes(1));
  expect(onWrite).not.toHaveBeenCalled();

  vi.mocked(confirmAction).mockResolvedValueOnce(true);
  setProdButton?.click();
  await eventually(() => expect(onWrite).toHaveBeenCalledWith('production', 'rev-20000000'));
});

it('loads a historical revision into the editable draft form', async () => {
  const status = createRawSnippet(() => ({ render: () => '<span>Active</span>' }));
  const draft = $state(publicationDraft(publication));

  const { target } = mountWithState(
    PublicationEditor,
    {
      kind: 'prompts',
      current: publication,
      busy: false,
      canPrice: false,
      canManage: true,
      canTrust: false,
      unsaved: false,
      inspected: null,
      status,
      projects: [{ id: 'proj-1', name: 'Core' }],
      servers: [],
      draft,
      onWrite: vi.fn(),
      onAbandon: vi.fn(),
      onChooseServer: vi.fn(),
      onSavePricing: vi.fn(),
      onAddTool: vi.fn(),
      onInspect: vi.fn()
    },
    { attach: true }
  );

  await eventually(() => expect(target.querySelectorAll('tbody tr').length).toBe(2));

  const olderRow = target.querySelectorAll('tbody tr')[1];
  const loadButton = findButton(olderRow, 'Load into draft');
  expect(loadButton).toBeTruthy();
  loadButton?.click();

  await eventually(() => {
    expect(draft.form.messages[0].content).toBe('Legacy system instruction.');
    expect(draft.form.temperature).toBe('0.1');
    expect(draft.form.maxOutputTokens).toBe('256');
  });
});

it('opens PromptRevisionDiff to compare draft against production and two immutable revisions side by side', async () => {
  const status = createRawSnippet(() => ({ render: () => '<span>Active</span>' }));
  const draft = $state(publicationDraft(publication));

  const { target } = mountWithState(
    PublicationEditor,
    {
      kind: 'prompts',
      current: publication,
      busy: false,
      canPrice: false,
      canManage: true,
      canTrust: false,
      unsaved: false,
      inspected: null,
      status,
      projects: [{ id: 'proj-1', name: 'Core' }],
      servers: [],
      draft,
      onWrite: vi.fn(),
      onAbandon: vi.fn(),
      onChooseServer: vi.fn(),
      onSavePricing: vi.fn(),
      onAddTool: vi.fn(),
      onInspect: vi.fn()
    },
    { attach: true }
  );

  await eventually(() => expect(findButton(target, 'Compare revisions')).toBeTruthy());
  clickButton(target, 'Compare revisions');

  await eventually(() => {
    expect(target.textContent).toContain('Compare prompt versions');
    expect(target.textContent).toContain('Legacy system instruction.');
    expect(target.textContent).toContain('Be helpful and concise.');
    expect(target.textContent).toContain('team');
    expect(target.textContent).toContain('0.1');
    expect(target.textContent).toContain('0.4');
  });

  const targetSelect = findControl(target, 'Target version', HTMLSelectElement);
  setFieldValue(targetSelect, 'rev-20000000');

  await eventually(() => {
    expect(target.textContent).toContain('Be helpful.');
    expect(target.textContent).toContain('0.3');
  });
});

it('resolves revision creators via GET /api/v1/users when permitted and falls back without fetching when unpermitted', async () => {
  let userFetches = 0;
  serve(
    routes({
      'GET /api/v1/users': () => {
        userFetches += 1;
        return {
          items: [
            { id: 'user-2222', display_name: 'Ada Lovelace', email: 'ada@example.test', active: true },
            { id: 'user-1111', display_name: '', email: 'grace@example.test', active: true }
          ]
        };
      }
    }),
    ['read', 'access_read']
  );

  const status = createRawSnippet(() => ({ render: () => '<span>Active</span>' }));
  const draft = $state(publicationDraft(publication));

  const permitted = mountWithState(
    PublicationEditor,
    {
      kind: 'prompts',
      current: publication,
      busy: false,
      canPrice: false,
      canManage: true,
      canTrust: false,
      unsaved: false,
      inspected: null,
      status,
      projects: [{ id: 'proj-1', name: 'Core' }],
      servers: [],
      draft,
      onWrite: vi.fn(),
      onAbandon: vi.fn(),
      onChooseServer: vi.fn(),
      onSavePricing: vi.fn(),
      onAddTool: vi.fn(),
      onInspect: vi.fn()
    },
    { attach: true }
  );

  await eventually(() => {
    expect(permitted.target.textContent).toContain('Ada Lovelace');
    expect(permitted.target.textContent).toContain('grace@example.test');
  });
  expect(userFetches).toBeGreaterThan(0);

  let nonAdminUserFetches = 0;
  serve(
    routes({
      'GET /api/v1/users': () => {
        nonAdminUserFetches += 1;
        return { items: [] };
      }
    }),
    ['read']
  );

  const unpermittedDraft = $state(publicationDraft(publication));
  const unpermitted = mountWithState(
    PublicationEditor,
    {
      kind: 'prompts',
      current: publication,
      busy: false,
      canPrice: false,
      canManage: false,
      canTrust: false,
      unsaved: false,
      inspected: null,
      status,
      projects: [{ id: 'proj-1', name: 'Core' }],
      servers: [],
      draft: unpermittedDraft,
      onWrite: vi.fn(),
      onAbandon: vi.fn(),
      onChooseServer: vi.fn(),
      onSavePricing: vi.fn(),
      onAddTool: vi.fn(),
      onInspect: vi.fn()
    },
    { attach: true }
  );

  await eventually(() => expect(unpermitted.target.querySelectorAll('tbody tr')).toHaveLength(2));
  expect(nonAdminUserFetches).toBe(0);
  expect(unpermitted.target.querySelectorAll('tbody tr')[0].textContent).toContain('user-222');
});
