import { createRawSnippet } from 'svelte';
import { expect, it, vi } from 'vitest';
import { confirmAction } from '#lib/components/confirm.js';
import { eventually } from '#test/eventually.js';
import { clickButton, findButton, mountWithState } from '#test/mount.js';
import { publicationDraft } from './form.js';
import type { Publication } from './publicationApi.js';
import PublicationEditor from './PublicationEditor.svelte';

vi.mock('#lib/components/confirm.js', () => ({ confirmAction: vi.fn() }));

const publication: Publication = {
  id: 'pub-1',
  project_id: 'proj-1',
  kind: 'prompt',
  name: 'Support Prompts',
  retired: false,
  revision_id: 'rev-1',
  etag: '"pub-1"',
  draft: {
    project_id: 'proj-1',
    name: 'Support Prompts',
    prompt: {
      messages: [{ role: 'user', content: 'Hello' }],
      variable_schema: { type: 'object', properties: {}, required: [], additionalProperties: false }
    }
  }
};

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
  expect(link?.getAttribute('href')).toContain('playground?prompt=pub-1&revision=rev-1');
});
