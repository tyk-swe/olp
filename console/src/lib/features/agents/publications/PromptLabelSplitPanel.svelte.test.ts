import { beforeEach, expect, it, vi } from 'vitest';
import { confirmAction } from '#lib/components/confirm.js';
import { ApiProblem } from '#lib/management/http.js';
import { eventually } from '#test/eventually.js';
import { clickButton, findButton, mountWithState } from '#test/mount.js';
import PromptLabelSplitPanel from './PromptLabelSplitPanel.svelte';
import { setPromptLabelSplit, type Publication, type RevisionSummary } from './publicationApi.js';

vi.mock('#lib/components/confirm.js', () => ({ confirmAction: vi.fn() }));
vi.mock('./publicationApi.js', async (importOriginal) => {
  const actual = await importOriginal<typeof import('./publicationApi.js')>();
  return { ...actual, setPromptLabelSplit: vi.fn() };
});

beforeEach(() => {
  vi.mocked(confirmAction).mockReset();
  vi.mocked(setPromptLabelSplit).mockReset();
});

const pub: Publication = {
  id: '11111111-1111-4111-8111-111111111111',
  project_id: '22222222-2222-4222-8222-222222222222',
  kind: 'prompt',
  name: 'Welcome',
  etag: '"etag-1"',
  revision_id: 'aaaa1111-1111-4111-8111-111111111111',
  retired: false,
  draft: {
    project_id: '22222222-2222-4222-8222-222222222222',
    name: 'Welcome',
    prompt: {
      messages: [{ role: 'user', content: 'Hi {{name}}' }],
      variable_schema: {
        type: 'object',
        properties: { name: { type: 'string' } },
        required: ['name'],
        additionalProperties: false
      }
    }
  },
  labels: { production: [{ revision_id: 'aaaa1111-1111-4111-8111-111111111111', weight: 100 }] }
};

const revisions: RevisionSummary[] = [
  {
    id: 'aaaa1111-1111-4111-8111-111111111111',
    publication_id: pub.id,
    created_by: 'user-1',
    digest: 'a'.repeat(64),
    created_at: '2026-12-27T08:00:00Z',
    current: true,
    labels: ['production'],
    label_weights: { production: 100 }
  },
  {
    id: 'bbbb2222-2222-4222-8222-222222222222',
    publication_id: pub.id,
    created_by: 'user-1',
    digest: 'b'.repeat(64),
    created_at: '2026-12-26T08:00:00Z',
    current: false,
    labels: [],
    label_weights: {}
  }
];

it('supports weighted split editing, 50/50 preset, and saving targets', async () => {
  const onUpdated = vi.fn();
  const updatedPub: Publication = {
    ...pub,
    etag: '"etag-2"',
    labels: {
      production: [
        { revision_id: revisions[0].id, weight: 50 },
        { revision_id: revisions[1].id, weight: 50 }
      ]
    }
  };
  vi.mocked(setPromptLabelSplit).mockResolvedValueOnce(updatedPub);

  const { target } = mountWithState(
    PromptLabelSplitPanel,
    { publication: pub, revisions, canManage: true, onUpdated },
    { attach: true }
  );

  // Add second candidate revision -> defaults to 90/10
  clickButton(target, 'Add revision to split');
  await eventually(() => expect(target.querySelectorAll('[data-testid^="split-row-"]').length).toBe(2));

  // Click 50 / 50 preset
  clickButton(target, '50 / 50');
  await eventually(() => {
    const inputs = Array.from(target.querySelectorAll<HTMLInputElement>('input[type="number"]'));
    expect(inputs.map((i) => i.value)).toEqual(['50', '50']);
  });

  // Save production split
  clickButton(target, 'Save production split');
  await eventually(() => expect(setPromptLabelSplit).toHaveBeenCalledTimes(1));
  expect(setPromptLabelSplit).toHaveBeenCalledWith(
    { id: pub.id, etag: pub.etag },
    'production',
    [
      { revision_id: revisions[0].id, weight: 50 },
      { revision_id: revisions[1].id, weight: 50 }
    ],
    false,
    expect.any(String)
  );
  expect(onUpdated).toHaveBeenCalledWith(updatedPub);
});

it('requires explicit acknowledgement when candidate revisions have incompatible variable schemas', async () => {
  const onUpdated = vi.fn();
  vi.mocked(setPromptLabelSplit)
    .mockRejectedValueOnce(
      new ApiProblem({
        status: 422,
        type: 'https://openllmproxy.dev/problems/incompatible_variable_schema',
        title: 'Unprocessable Entity',
        detail: 'Candidate revisions require incompatible variable schemas.'
      })
    )
    .mockResolvedValueOnce(pub);

  const { target } = mountWithState(
    PromptLabelSplitPanel,
    { publication: pub, revisions, canManage: true, onUpdated },
    { attach: true }
  );

  clickButton(target, 'Add revision to split');
  await eventually(() => expect(target.querySelectorAll('[data-testid^="split-row-"]').length).toBe(2));

  clickButton(target, 'Save production split');
  await eventually(() => expect(target.textContent).toContain('Incompatible variable schemas detected'));

  const checkbox = target.querySelector<HTMLInputElement>('input[type="checkbox"]');
  expect(checkbox).toBeTruthy();
  checkbox!.click();
  await eventually(() => expect(checkbox!.checked).toBe(true));

  expect(findButton(target, 'Save production split')?.disabled).toBe(false);
  clickButton(target, 'Save production split');
  await eventually(() =>
    expect(setPromptLabelSplit).toHaveBeenLastCalledWith(
      { id: pub.id, etag: pub.etag },
      'production',
      expect.any(Array),
      true,
      expect.any(String)
    )
  );
});

it('requires danger confirmation before promoting 100% on production and skips confirmation on staging', async () => {
  const onUpdated = vi.fn();
  vi.mocked(setPromptLabelSplit).mockResolvedValue(pub);

  const { target } = mountWithState(
    PromptLabelSplitPanel,
    { publication: pub, revisions, canManage: true, onUpdated },
    { attach: true }
  );

  // Cancel production promotion -> aborts without API call
  vi.mocked(confirmAction).mockResolvedValueOnce(false);
  clickButton(target, 'Promote 100%');
  await eventually(() => expect(confirmAction).toHaveBeenCalledTimes(1));
  expect(confirmAction).toHaveBeenLastCalledWith(
    expect.objectContaining({
      title: 'Promote aaaa1111 to 100% production?',
      confirmLabel: 'Promote 100%',
      danger: true
    })
  );
  expect(setPromptLabelSplit).not.toHaveBeenCalled();

  // Confirm production promotion -> calls setPromptLabelSplit with weight 100
  vi.mocked(confirmAction).mockResolvedValueOnce(true);
  clickButton(target, 'Promote 100%');
  await eventually(() => expect(setPromptLabelSplit).toHaveBeenCalledTimes(1));
  expect(setPromptLabelSplit).toHaveBeenLastCalledWith(
    { id: pub.id, etag: pub.etag },
    'production',
    [{ revision_id: revisions[0].id, weight: 100 }],
    false,
    expect.any(String)
  );
  expect(onUpdated).toHaveBeenCalledTimes(1);

  // Switch to Staging -> promotes without confirmation modal
  clickButton(target, 'Staging');
  clickButton(target, 'Promote 100%');
  await eventually(() => expect(setPromptLabelSplit).toHaveBeenCalledTimes(2));
  expect(confirmAction).toHaveBeenCalledTimes(2);
  expect(setPromptLabelSplit).toHaveBeenLastCalledWith(
    { id: pub.id, etag: pub.etag },
    'staging',
    [{ revision_id: revisions[0].id, weight: 100 }],
    false,
    expect.any(String)
  );
});
