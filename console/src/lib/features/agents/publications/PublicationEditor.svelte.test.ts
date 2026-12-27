import { createRawSnippet, flushSync } from 'svelte';
import { beforeEach, expect, it, vi } from 'vitest';
import { confirmAction } from '#lib/components/confirm.js';
import { eventually } from '#test/eventually.js';
import { clickButton, findButton, findControl, mountWithState, setFieldValue } from '#test/mount.js';
import { listEvalDatasets, listEvalRuns } from './evalApi.js';
import { publicationDraft } from './form.js';
import {
  getPromptMetrics,
  getRevision,
  listRevisions,
  setPromptLabelSplit,
  type Publication,
  type Revision,
  type RevisionSummary
} from './publicationApi.js';
import PublicationEditor from './PublicationEditor.svelte';

vi.mock('#lib/components/confirm.js', () => ({ confirmAction: vi.fn() }));
vi.mock('./publicationApi.js', async (importOriginal) => {
  const actual = await importOriginal<typeof import('./publicationApi.js')>();
  return {
    ...actual,
    listRevisions: vi.fn(),
    getRevision: vi.fn(),
    getPromptMetrics: vi.fn(),
    setPromptLabelSplit: vi.fn()
  };
});
vi.mock('./evalApi.js', async (importOriginal) => {
  const actual = await importOriginal<typeof import('./evalApi.js')>();
  return { ...actual, listEvalDatasets: vi.fn(), listEvalRuns: vi.fn() };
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
  vi.mocked(getPromptMetrics).mockReset();
  vi.mocked(setPromptLabelSplit).mockReset();
  vi.mocked(listEvalDatasets).mockReset();
  vi.mocked(listEvalRuns).mockReset();
  vi.mocked(listRevisions).mockResolvedValue(revisionSummaries);
  vi.mocked(getRevision).mockImplementation(async (_kind, _pubId, revId) => revisionDetails[revId]);
  vi.mocked(getPromptMetrics).mockResolvedValue({
    publication_id: 'pub-1',
    start: '2026-12-20T00:00:00Z',
    end: '2026-12-27T00:00:00Z',
    items: []
  });
  vi.mocked(listEvalDatasets).mockResolvedValue({ items: [], next_cursor: null });
  vi.mocked(listEvalRuns).mockResolvedValue({ items: [], next_cursor: null });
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

  clickButton(target, 'Revisions and rollout');

  await eventually(() => {
    expect(target.textContent).toContain('rev-20000000');
    expect(target.textContent).toContain('rev-10000000');
  });

  expect(target.textContent).toContain('user-2222');
  expect(target.textContent).toContain('user-1111');
  expect(target.textContent).toContain('aaaaaaaaaaaa');
  expect(target.textContent).toContain('bbbbbbbbbbbb');
  expect(target.textContent).toContain('current');
  expect(target.textContent).toContain('staging');
  expect(target.textContent).toContain('production');

  const firstRow = target.querySelectorAll('tbody tr')[0];
  const setProdButton = findButton(firstRow, 'Set production');
  expect(setProdButton?.disabled).toBe(false);

  vi.mocked(confirmAction).mockResolvedValueOnce(false);
  setProdButton?.click();
  await eventually(() => expect(confirmAction).toHaveBeenCalledTimes(1));
  expect(confirmAction).toHaveBeenLastCalledWith(
    expect.objectContaining({
      title: 'Promote rev-2000 to 100% production?',
      confirmLabel: 'Promote 100%',
      danger: true
    })
  );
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

  clickButton(target, 'Revisions and rollout');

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

  clickButton(target, 'Revisions and rollout');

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

it('renders four workflow tabs for existing prompts, scopes sticky footer to Draft, and removes duplicate revision picker', async () => {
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

  const tabs = Array.from(
    target.querySelectorAll<HTMLButtonElement>('[role="tablist"][aria-label="Prompt editor sections"] [role="tab"]')
  );
  expect(tabs.map((tab) => tab.textContent?.trim())).toEqual([
    'Draft',
    'Revisions and rollout',
    'Metrics',
    'Evaluations'
  ]);
  expect(tabs[0].getAttribute('aria-selected')).toBe('true');

  // Draft tab has sticky footer and collapsed Retire details; operational panels are not mounted
  expect(target.querySelector('.form-actions.is-sticky')).toBeTruthy();
  expect(findButton(target, 'Save draft')).toBeTruthy();
  expect(target.querySelector('details.advanced')?.hasAttribute('open')).toBe(false);
  expect(target.querySelector('[data-testid="prompt-label-split-panel"]')).toBeNull();
  expect(target.querySelector('[data-testid="prompt-revision-metrics"]')).toBeNull();
  expect(getPromptMetrics).not.toHaveBeenCalled();
  expect(listEvalDatasets).not.toHaveBeenCalled();

  // Keyboard navigation moves to Revisions and rollout
  tabs[0].focus();
  tabs[0].dispatchEvent(new KeyboardEvent('keydown', { key: 'ArrowRight', bubbles: true }));
  flushSync();
  expect(tabs[1].getAttribute('aria-selected')).toBe('true');
  expect(document.activeElement).toBe(tabs[1]);

  // Sticky footer and duplicate Selected revision picker are absent on Revisions and rollout
  expect(target.querySelector('.form-actions.is-sticky')).toBeNull();
  expect(findButton(target, 'Save draft')).toBeUndefined();
  expect(findButton(target, 'Inspect immutable revision')).toBeUndefined();
  expect(target.textContent).not.toContain('Selected revision');
  expect(target.querySelector('[data-testid="prompt-label-split-panel"]')).toBeTruthy();

  // Metrics tab mounts PromptRevisionMetrics lazily without sticky footer
  clickButton(target, 'Metrics');
  await eventually(() => expect(getPromptMetrics).toHaveBeenCalledTimes(1));
  expect(target.querySelector('.form-actions.is-sticky')).toBeNull();
  expect(target.querySelector('[data-testid="prompt-revision-metrics"]')).toBeTruthy();

  // Evaluations tab mounts PromptEvalPanel lazily without sticky footer
  clickButton(target, 'Evaluations');
  await eventually(() => expect(listEvalDatasets).toHaveBeenCalledTimes(1));
  expect(target.querySelector('.form-actions.is-sticky')).toBeNull();
  expect(target.querySelector('[data-testid="prompt-eval-panel"]')).toBeTruthy();
});

it('shows unsaved indicator on Draft tab and disables publish and label promotion when unsaved', async () => {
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
      unsaved: true,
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

  const draftTab = target.querySelector<HTMLButtonElement>(
    '[role="tablist"][aria-label="Prompt editor sections"] [role="tab"]'
  );
  expect(draftTab?.querySelector('.unsaved-dot')).toBeTruthy();
  expect(draftTab?.textContent).toContain('(unsaved changes)');
  expect(findButton(target, 'Publish saved draft')?.disabled).toBe(true);

  clickButton(target, 'Revisions and rollout');
  await eventually(() => expect(target.querySelectorAll('tbody tr').length).toBe(2));

  const firstRow = target.querySelectorAll('tbody tr')[0];
  expect(findButton(firstRow, 'Set staging')?.disabled).toBe(true);
  expect(findButton(firstRow, 'Set production')?.disabled).toBe(true);
  expect(draftTab?.querySelector('.unsaved-dot')).toBeTruthy();
});

it('confirms production promotion in Metrics tab and aborts when cancelled', async () => {
  const onPublicationUpdated = vi.fn();
  const status = createRawSnippet(() => ({ render: () => '<span>Active</span>' }));
  const draft = $state(publicationDraft(publication));

  vi.mocked(getPromptMetrics).mockResolvedValueOnce({
    publication_id: 'pub-1',
    start: '2026-12-20T00:00:00Z',
    end: '2026-12-27T00:00:00Z',
    items: [
      {
        revision_id: 'rev-20000000',
        label: 'production',
        requests: 42,
        errors: 0,
        error_rate: 0,
        mean_latency_ms: 120,
        p95_latency_ms: 210,
        input_tokens: 1000,
        output_tokens: 500,
        estimated_cost: '0.04'
      }
    ]
  });
  vi.mocked(setPromptLabelSplit).mockResolvedValueOnce({
    ...publication,
    etag: '"pub-2"',
    labels: { production: [{ revision_id: 'rev-20000000', weight: 100 }] }
  });

  const { target } = mountWithState(
    PublicationEditor,
    {
      kind: 'prompts',
      current: {
        ...publication,
        labels: {
          production: [
            { revision_id: 'rev-20000000', weight: 50 },
            { revision_id: 'rev-10000000', weight: 50 }
          ]
        }
      },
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
      onInspect: vi.fn(),
      onPublicationUpdated
    },
    { attach: true }
  );

  clickButton(target, 'Metrics');
  await eventually(() => expect(findButton(target, 'Promote 100%')).toBeTruthy());

  vi.mocked(confirmAction).mockResolvedValueOnce(false);
  clickButton(target, 'Promote 100%');
  await eventually(() => expect(confirmAction).toHaveBeenCalledTimes(1));
  expect(confirmAction).toHaveBeenLastCalledWith(
    expect.objectContaining({
      title: 'Promote rev-2000 to 100% production?',
      confirmLabel: 'Promote 100%',
      danger: true
    })
  );
  expect(setPromptLabelSplit).not.toHaveBeenCalled();

  vi.mocked(confirmAction).mockResolvedValueOnce(true);
  clickButton(target, 'Promote 100%');
  await eventually(() => expect(setPromptLabelSplit).toHaveBeenCalledTimes(1));
  expect(onPublicationUpdated).toHaveBeenCalledTimes(1);
});

it('keeps new unsaved prompts and non-prompt publications out of the tabbed prompt workspace', () => {
  const status = createRawSnippet(() => ({ render: () => '<span>Active</span>' }));
  const newDraft = $state(publicationDraft(null));

  const newPromptView = mountWithState(
    PublicationEditor,
    {
      kind: 'prompts',
      current: null,
      busy: false,
      canPrice: false,
      canManage: true,
      canTrust: false,
      unsaved: false,
      inspected: null,
      status,
      projects: [{ id: 'proj-1', name: 'Core' }],
      servers: [],
      draft: newDraft,
      onWrite: vi.fn(),
      onAbandon: vi.fn(),
      onChooseServer: vi.fn(),
      onSavePricing: vi.fn(),
      onAddTool: vi.fn(),
      onInspect: vi.fn()
    },
    { attach: true }
  );

  expect(newPromptView.target.querySelector('[role="tablist"][aria-label="Prompt editor sections"]')).toBeNull();
  expect(newPromptView.target.querySelector('.form-actions.is-sticky')).toBeTruthy();

  const toolsetPub: Publication = {
    id: 'ts-1',
    project_id: 'proj-1',
    kind: 'toolset',
    name: 'Core Tools',
    retired: false,
    revision_id: 'rev-10000000',
    etag: '"ts-1"',
    draft: { project_id: 'proj-1', name: 'Core Tools', toolset: { tools: [] } }
  };
  const toolsetDraft = $state(publicationDraft(toolsetPub));

  const toolsetView = mountWithState(
    PublicationEditor,
    {
      kind: 'toolsets',
      current: toolsetPub,
      busy: false,
      canPrice: false,
      canManage: true,
      canTrust: false,
      unsaved: false,
      inspected: null,
      status,
      projects: [{ id: 'proj-1', name: 'Core' }],
      servers: [],
      draft: toolsetDraft,
      onWrite: vi.fn(),
      onAbandon: vi.fn(),
      onChooseServer: vi.fn(),
      onSavePricing: vi.fn(),
      onAddTool: vi.fn(),
      onInspect: vi.fn()
    },
    { attach: true }
  );

  expect(toolsetView.target.querySelector('[role="tablist"][aria-label="Prompt editor sections"]')).toBeNull();
  expect(findButton(toolsetView.target, 'Inspect immutable revision')).toBeTruthy();
  expect(toolsetView.target.querySelector('.form-actions.is-sticky')).toBeTruthy();
});
