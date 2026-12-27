import { expect, it, vi } from 'vitest';
import { ApiProblem } from '#lib/management/http.js';
import { eventually } from '#test/eventually.js';
import { clickButton, findButton, mountWithState, setFieldValue } from '#test/mount.js';
import PromptLabelSplitPanel from './PromptLabelSplitPanel.svelte';
import { setPromptLabelSplit, type Publication, type RevisionSummary } from './publicationApi.js';
import { formatRevisionOptionLabel } from './revisionLabel.js';

vi.mock('./publicationApi.js', async (importOriginal) => {
  const actual = await importOriginal<typeof import('./publicationApi.js')>();
  return { ...actual, setPromptLabelSplit: vi.fn() };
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

it('switches labels with SegmentedRadioGroup and formats revision options with the shared label helper', async () => {
  const splitPub: Publication = {
    ...pub,
    labels: {
      production: [
        { revision_id: revisions[0].id, weight: 80 },
        { revision_id: revisions[1].id, weight: 20 }
      ],
      staging: [{ revision_id: revisions[1].id, weight: 100 }]
    }
  };

  const { target } = mountWithState(
    PromptLabelSplitPanel,
    { publication: splitPub, revisions, canManage: true, onUpdated: vi.fn() },
    { attach: true }
  );

  const radios = Array.from(target.querySelectorAll<HTMLInputElement>('input[type="radio"]'));
  expect(radios.map((radio) => radio.value)).toEqual(['production', 'staging']);
  expect(radios[0].checked).toBe(true);
  expect(target.textContent).toContain('Production (Split)');
  expect(target.textContent).toContain('Staging');
  expect(target.querySelector('[role="tab"]')).toBeNull();

  const select = target.querySelector<HTMLSelectElement>('select[aria-label="Revision 1"]');
  expect(select).toBeTruthy();
  expect(Array.from(select!.options).map((opt) => opt.textContent)).toEqual(
    revisions.map((rev) => formatRevisionOptionLabel(rev))
  );

  radios[1].click();
  await eventually(() => {
    expect(radios[1].checked).toBe(true);
    expect(findButton(target, 'Save staging split')).toBeTruthy();
    expect(target.querySelectorAll('[data-testid^="split-row-"]').length).toBe(1);
  });
});

it('keeps cleared weight fields empty, shows an inline error, and disables saving without coercing to 0', async () => {
  const { target } = mountWithState(
    PromptLabelSplitPanel,
    { publication: pub, revisions, canManage: true, onUpdated: vi.fn() },
    { attach: true }
  );

  const weightInput = target.querySelector<HTMLInputElement>('input[aria-label="Weight percent for revision 1"]');
  expect(weightInput).toBeTruthy();
  expect(weightInput!.closest('.form-field-control.has-unit')).toBeTruthy();

  setFieldValue(weightInput!, '');
  await eventually(() => {
    expect(weightInput!.value).toBe('');
    expect(weightInput!.getAttribute('aria-invalid')).toBe('true');
    expect(target.textContent).toContain('Enter a whole number between 1 and 100.');
    expect(findButton(target, 'Save production split')?.disabled).toBe(true);
  });

  const totalBadge = target.querySelector('.split-summary .badge');
  expect(totalBadge?.textContent?.trim()).toBe('Total: 0%');
  expect(totalBadge?.classList.contains('success')).toBe(false);
  expect(totalBadge?.classList.contains('danger')).toBe(true);

  setFieldValue(weightInput!, '100');
  await eventually(() => {
    expect(weightInput!.value).toBe('100');
    expect(weightInput!.getAttribute('aria-invalid')).toBeNull();
    expect(findButton(target, 'Save production split')?.disabled).toBe(false);
    expect(totalBadge?.classList.contains('success')).toBe(true);
  });
});

it('flags duplicate revisions with a non-success total badge and inline error even when weights total 100%', async () => {
  const { target } = mountWithState(
    PromptLabelSplitPanel,
    { publication: pub, revisions, canManage: true, onUpdated: vi.fn() },
    { attach: true }
  );

  clickButton(target, 'Add revision to split');
  await eventually(() => expect(target.querySelectorAll('[data-testid^="split-row-"]').length).toBe(2));

  const secondSelect = target.querySelector<HTMLSelectElement>('select[aria-label="Revision 2"]');
  expect(secondSelect).toBeTruthy();
  setFieldValue(secondSelect!, revisions[0].id);

  await eventually(() => {
    expect(target.textContent).toContain('Each revision can only appear once in a split.');
    expect(secondSelect!.getAttribute('aria-invalid')).toBe('true');
    expect(findButton(target, 'Save production split')?.disabled).toBe(true);
  });

  const totalBadge = target.querySelector('.split-summary .badge');
  expect(totalBadge?.textContent?.trim()).toBe('Total: 100%');
  expect(totalBadge?.classList.contains('success')).toBe(false);
  expect(totalBadge?.classList.contains('danger')).toBe(true);

  setFieldValue(secondSelect!, revisions[1].id);
  await eventually(() => {
    expect(secondSelect!.getAttribute('aria-invalid')).toBeNull();
    expect(totalBadge?.classList.contains('success')).toBe(true);
    expect(findButton(target, 'Save production split')?.disabled).toBe(false);
  });
});

it('shows a warning total badge and inline total error when weights do not sum to 100%', async () => {
  const { target } = mountWithState(
    PromptLabelSplitPanel,
    { publication: pub, revisions, canManage: true, onUpdated: vi.fn() },
    { attach: true }
  );

  clickButton(target, 'Add revision to split');
  await eventually(() => expect(target.querySelectorAll('[data-testid^="split-row-"]').length).toBe(2));

  const firstWeight = target.querySelector<HTMLInputElement>('input[aria-label="Weight percent for revision 1"]');
  expect(firstWeight).toBeTruthy();
  setFieldValue(firstWeight!, '60');

  await eventually(() => {
    const totalBadge = target.querySelector('.split-summary .badge');
    expect(totalBadge?.textContent?.trim()).toBe('Total: 70%');
    expect(totalBadge?.classList.contains('warning')).toBe(true);
    expect(totalBadge?.classList.contains('success')).toBe(false);
    expect(target.textContent).toContain('Weights must total 100% (currently 70%).');
    expect(findButton(target, 'Save production split')?.disabled).toBe(true);
  });
});
