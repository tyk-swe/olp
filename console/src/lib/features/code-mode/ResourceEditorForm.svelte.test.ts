import { describe, expect, it, vi } from 'vitest';
import { createRawSnippet, flushSync } from 'svelte';
import { confirmAction } from '#lib/components/confirm.js';
import { formProblem, type Validation } from '#lib/editing/validation.js';
import { ApiProblem } from '#lib/management/http.js';
import { authLifecycle } from '#lib/session/lifecycle.js';
import { problem, routes, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { clickButton, findButton, findControl, mountWithState, setFieldValue, submitForm } from '#test/mount.js';
import AccountEditor from '#lib/features/code-mode/accounts/AccountEditor.svelte';
import PoolEditor from './PoolEditor.svelte';
import { codeAccount, codePool } from './test/fixtures';
import ResourceEditorForm from './ResourceEditorForm.svelte';

vi.mock('#lib/components/confirm.js', () => ({ confirmAction: vi.fn() }));
vi.mock('$app/navigation', () => ({ beforeNavigate: vi.fn() }));

type Input = { name: string };
type FormOverrides = {
  creating?: boolean;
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
    creating: overrides.creating ?? true,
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
  it('marks the invalid pool weight and sends only the corrected value', async () => {
    const account = codeAccount({ name: 'Primary' });
    const current = codePool({ kind: 'shared', account_ids: [account.id], account_weights: { [account.id]: 3 } });
    const save = vi.fn(async (request: Request) => {
      expect(await request.json()).toMatchObject({ account_weights: { [account.id]: 4 } });
      return current;
    });
    serve(routes({ [`PUT /api/v1/code/pools/${current.id}`]: save }));
    const onSaved = vi.fn(async () => undefined);
    const { target } = mountWithState(
      PoolEditor,
      {
        current,
        projectId: current.project_id,
        accounts: [account],
        allowed: true,
        onDraftChange: vi.fn(),
        onSaved,
        onCancel: vi.fn()
      },
      { attach: true }
    );
    const weight = findControl(target, 'Weight for Primary');
    setFieldValue(weight, '1.5');
    const disclosure = weight.closest('details')!;
    disclosure.open = false;
    submitForm(target);
    expect(weight.getAttribute('aria-invalid')).toBe('true');
    await eventually(() => expect(disclosure.open).toBe(true));
    expect(document.activeElement).toBe(weight);
    expect(save).not.toHaveBeenCalled();
    setFieldValue(weight, '4');
    submitForm(target);
    await eventually(() => expect(onSaved).toHaveBeenCalledOnce());
    expect(save).toHaveBeenCalledOnce();
  });

  it('shows failed account provider lookups and allows cancelling without enabling save', async () => {
    const lookup = Promise.withResolvers<Response>();
    serve(
      routes({
        'GET /api/v1/providers': {
          items: [{ id: 'provider', project_id: 'project', name: 'Fixture', kind: 'plugin' }]
        },
        'GET /api/v1/providers/provider': () => lookup.promise
      })
    );
    vi.stubGlobal(
      'confirm',
      vi.fn(() => true)
    );
    const onCancel = vi.fn();
    const { target } = mountWithState(
      AccountEditor,
      { projectId: 'project', allowed: true, onDraftChange: vi.fn(), onSaved: vi.fn(async () => undefined), onCancel },
      { configureClient: (client) => client.setDefaultOptions({ queries: { retry: false } }) }
    );
    const provider = findControl(target, 'Subscription connection', HTMLSelectElement);
    await eventually(() => expect(provider.options.length).toBe(2));
    setFieldValue(provider, 'provider', 'change');
    expect(submitButton(target)?.disabled).toBe(true);

    lookup.resolve(problem(503, 'Provider lookup failed'));
    await eventually(() => expect(target.textContent).toMatch(/Close and\s+reopen to retry\./));
    expect(submitButton(target)?.disabled).toBe(true);
    const cancel = findButton(target, 'Cancel');
    expect(cancel?.disabled).toBe(false);
    cancel?.click();
    expect(onCancel).toHaveBeenCalledOnce();
  });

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

  it('saves only once while a request is in flight and clears the draft after success', async () => {
    const pending = Promise.withResolvers<void>();
    const persist = vi.fn(() => pending.promise);
    const { target, onDraftChange, onSaved } = renderForm({ persist });
    const input = target.querySelector<HTMLInputElement>('#sample-name');
    if (!input) throw new Error('Sample input missing');
    setFieldValue(input, 'Updated');
    expect(onDraftChange).toHaveBeenLastCalledWith(true);

    submitForm(target);
    expect(submitButton(target)?.textContent?.trim()).toBe('Saving…');
    expect(submitButton(target)?.disabled).toBe(true);
    submitForm(target);
    expect(persist).toHaveBeenCalledOnce();

    pending.resolve();
    await eventually(() => expect(onSaved).toHaveBeenCalledOnce());
    expect(submitButton(target)?.textContent?.trim()).toBe('Save');
    expect(onDraftChange).toHaveBeenLastCalledWith(false);
  });

  it('retries an unanswered create with the same request identity', async () => {
    const persist = vi.fn(async () => undefined);
    persist.mockRejectedValueOnce(new TypeError('Network error'));
    const { target, onSaved } = renderForm({ persist });

    submitForm(target);
    await eventually(() => expect(submitButton(target)?.textContent?.trim()).toBe('Retry save'));
    expect(alertText(target)).toBeTruthy();
    expect(target.querySelector('fieldset')?.disabled).toBe(true);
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

  it('asks before discarding edits and keeps them when the user declines', () => {
    const confirm = vi.fn().mockReturnValueOnce(false).mockReturnValueOnce(true);
    vi.stubGlobal('confirm', confirm);
    const { target, onCancel } = renderForm();
    const input = target.querySelector<HTMLInputElement>('#sample-name');
    if (!input) throw new Error('Sample input missing');
    setFieldValue(input, 'Dirty');

    clickButton(target, 'Cancel');
    expect(onCancel).not.toHaveBeenCalled();
    clickButton(target, 'Cancel');
    expect(onCancel).toHaveBeenCalledOnce();
    expect(confirm).toHaveBeenCalledTimes(2);
  });

  it('starts a different request only after confirming an uncertain submission', async () => {
    const persist = vi.fn<(input: Input, requestId: string) => Promise<void>>(async () => undefined);
    persist.mockRejectedValueOnce(new TypeError('Network error'));
    vi.mocked(confirmAction).mockResolvedValueOnce(false).mockResolvedValueOnce(true);
    const { target, onSaved } = renderForm({ persist });
    submitForm(target);
    await eventually(() => expect(findButton(target, 'Edit request')).toBeDefined());

    clickButton(target, 'Edit request');
    await Promise.resolve();
    flushSync();
    expect(submitButton(target)?.textContent?.trim()).toBe('Retry save');

    clickButton(target, 'Edit request');
    await eventually(() => expect(submitButton(target)?.textContent?.trim()).toBe('Save'));
    expect(alertText(target)).toBe('');

    submitForm(target);
    await eventually(() => expect(onSaved).toHaveBeenCalledOnce());
    expect(persist.mock.calls[1][1]).not.toBe(persist.mock.calls[0][1]);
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

  it('resets busy, error, draft and locked state when the principal changes and ignores late settlement', async () => {
    const listeners: Array<() => void> = [];
    vi.spyOn(authLifecycle, 'onPrincipalChange').mockImplementation((listener) => {
      listeners.push(listener);
      return () => {};
    });
    const pending = Promise.withResolvers<void>();
    const persist = vi.fn(() => pending.promise);
    const { target, onSaved, onDraftChange } = renderForm({ persist });
    const input = target.querySelector<HTMLInputElement>('#sample-name');
    if (!input) throw new Error('Sample input missing');
    setFieldValue(input, 'Principal A edit');

    submitForm(target);
    expect(submitButton(target)?.textContent?.trim()).toBe('Saving…');
    expect(submitButton(target)?.disabled).toBe(true);

    for (const listener of listeners) listener();
    flushSync();

    expect(submitButton(target)?.textContent?.trim()).toBe('Save');
    expect(submitButton(target)?.disabled).toBe(false);
    expect(alertText(target)).toBe('');
    expect(onDraftChange).toHaveBeenLastCalledWith(false);

    pending.resolve();
    await Promise.resolve();
    flushSync();

    expect(onSaved).not.toHaveBeenCalled();
    expect(alertText(target)).toBe('');

    persist.mockRejectedValueOnce(new TypeError('Network error'));
    submitForm(target);
    await eventually(() => expect(submitButton(target)?.textContent?.trim()).toBe('Retry save'));
    expect(target.querySelector('fieldset')?.disabled).toBe(true);

    for (const listener of listeners) listener();
    flushSync();

    expect(submitButton(target)?.textContent?.trim()).toBe('Save');
    expect(target.querySelector('fieldset')?.disabled).toBe(false);
    expect(findButton(target, 'Edit request')).toBeUndefined();
    expect(alertText(target)).toBe('');
    expect(onDraftChange).toHaveBeenLastCalledWith(false);
  });
});
