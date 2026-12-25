import { describe, expect, it, vi } from 'vitest';
import { createRawSnippet } from 'svelte';
import { formProblem, type Validation } from '#lib/editing/validation.js';
import { ApiProblem } from '#lib/management/http.js';
import { eventually } from '#test/eventually.js';
import { mountWithState, setFieldValue, submitForm } from '#test/mount.js';
import ResourceEditorForm from './ResourceEditorForm.svelte';

vi.mock('$app/navigation', () => ({ beforeNavigate: vi.fn() }));

type Input = { name: string };
type FormOverrides = {
  allowed?: boolean;
  enrolling?: boolean;
  saveBlocked?: boolean;
  validate?: () => Validation<Input, never>;
  persist?: (input: Input, requestId: string) => Promise<unknown>;
  onDraftChange?: (dirty: boolean) => void;
  onSaved?: () => Promise<void>;
  onCancel?: () => void;
};

const sampleFields = createRawSnippet(() => ({ render: () => '<input id="sample-name" value="Example" />' }));

function renderForm(overrides: FormOverrides = {}) {
  const persist =
    overrides.persist ?? vi.fn<(input: Input, requestId: string) => Promise<unknown>>(async () => undefined);
  const onDraftChange = overrides.onDraftChange ?? vi.fn<(dirty: boolean) => void>();
  const onSaved = overrides.onSaved ?? vi.fn<() => Promise<void>>(async () => undefined);
  const onCancel = overrides.onCancel ?? vi.fn<() => void>();
  const mounted = mountWithState(ResourceEditorForm<Input>, {
    title: 'resource',
    allowed: overrides.allowed ?? true,
    enrolling: overrides.enrolling ?? false,
    saveBlocked: overrides.saveBlocked ?? false,
    validate: overrides.validate ?? (() => ({ ok: true, value: { name: 'Example' } })),
    persist,
    onDraftChange,
    onSaved,
    onCancel,
    children: sampleFields
  });
  return { target: mounted.target, unmount: mounted.unmount, persist, onDraftChange, onSaved, onCancel };
}

function alertText(target: ParentNode): string {
  return target.querySelector('[role="alert"]')?.textContent?.trim() ?? '';
}

function submitButton(target: ParentNode): HTMLButtonElement | null {
  return target.querySelector<HTMLButtonElement>('[type="submit"]');
}

describe('code-mode resource editor submissions', () => {
  it.each([{ allowed: false }, { saveBlocked: true }, { enrolling: true }])(
    'does not submit when permission or another operation blocks it',
    (options) => {
      const persist = vi.fn(async () => undefined);
      const { target } = renderForm({ ...options, persist });

      submitForm(target);

      expect(persist).not.toHaveBeenCalled();
    }
  );

  it('reports client validation failures without sending a request', () => {
    const persist = vi.fn(async () => undefined);
    const { target } = renderForm({ persist, validate: () => formProblem('Set at least one token limit.') });

    submitForm(target);

    expect(persist).not.toHaveBeenCalled();
    expect(alertText(target)).toBe('Set at least one token limit.');
  });

  it('retries an unanswered create with the same request identity', async () => {
    const persist = vi.fn(async () => undefined);
    persist.mockRejectedValueOnce(new TypeError('Network error'));
    const { target, onSaved } = renderForm({ persist });

    submitForm(target);
    await eventually(() => expect(alertText(target)).toBeTruthy());
    expect(alertText(target)).toBeTruthy();
    expect(target.querySelector('fieldset')?.disabled).toBe(false);
    expect(onSaved).not.toHaveBeenCalled();

    submitForm(target);
    await eventually(() => expect(onSaved).toHaveBeenCalledOnce());
    expect(persist).toHaveBeenCalledTimes(2);
    expect(persist.mock.calls[1]).toEqual(persist.mock.calls[0]);
    expect(submitButton(target)?.textContent?.trim()).toBe('Save');
    expect(alertText(target)).toBe('');
  });

  it('shows a definite rejection without locking the create request', async () => {
    const persist = vi.fn(async () => undefined);
    persist.mockRejectedValueOnce(new ApiProblem({ title: 'Invalid resource', status: 400 }));
    const { target, onSaved } = renderForm({ persist });

    submitForm(target);
    await eventually(() => expect(alertText(target)).toBe('Invalid resource'));
    expect(submitButton(target)?.textContent?.trim()).toBe('Save');
    expect(target.querySelector('fieldset')?.disabled).toBe(false);
    expect(onSaved).not.toHaveBeenCalled();
  });

  it('keeps a create saved when the follow-up after the write fails', async () => {
    const persist = vi.fn(async () => undefined);
    const onSaved = vi
      .fn<() => Promise<void>>(async () => undefined)
      .mockRejectedValueOnce(new TypeError('Refresh failed'));
    const { target, onDraftChange } = renderForm({ persist, onSaved });
    const input = target.querySelector<HTMLInputElement>('#sample-name');
    if (!input) throw new Error('Sample input missing');
    setFieldValue(input, 'Changed');

    submitForm(target);
    await eventually(() => expect(alertText(target)).toMatch(/^Changes saved/));
    expect(submitButton(target)?.textContent?.trim()).toBe('Save');
    expect(onDraftChange).toHaveBeenLastCalledWith(false);
  });

  it('sends edits as a new request after a lost response', async () => {
    const persist = vi.fn<(input: Input, requestId: string) => Promise<void>>(async () => undefined);
    persist.mockRejectedValueOnce(new TypeError('Network error'));
    const { target, onSaved } = renderForm({
      persist,
      validate: () => ({ ok: true, value: { name: persist.mock.calls.length ? 'Edited' : 'Original' } })
    });
    submitForm(target);
    await eventually(() => expect(alertText(target)).toBeTruthy());
    expect(target.querySelector('fieldset')?.disabled).toBe(false);
    submitForm(target);
    await eventually(() => expect(onSaved).toHaveBeenCalledOnce());
    expect(persist.mock.calls[1][1]).not.toBe(persist.mock.calls[0][1]);
  });

  it('renders a semantic section landmark for the code-mode editor shell', () => {
    const { target } = renderForm();
    const section = target.querySelector('section.editor-shell[aria-label="Code-mode resource editor"]');
    expect(section).not.toBeNull();
    expect(target.querySelector('div.editor-shell')).toBeNull();
  });

  it('ignores a completed request after the editor is closed', async () => {
    const pending = Promise.withResolvers<void>();
    const { target, unmount, onSaved, onDraftChange } = renderForm({ persist: () => pending.promise });
    submitForm(target);
    await unmount();
    pending.resolve();
    await Promise.resolve();

    expect(onSaved).not.toHaveBeenCalled();
    expect(onDraftChange).toHaveBeenLastCalledWith(false);
  });
});
