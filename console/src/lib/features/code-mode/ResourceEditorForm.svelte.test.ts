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
import RouteEditor from './routes/RouteEditor.svelte';
import { codeAccount, codePool, codeRoute } from './test/fixtures';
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
  it('keeps explicit direct and fallback runners across billing changes and refuses stale selections', async () => {
    const current = codeRoute({ models: ['small', 'large'], initial_recovery_attempts: 1 });
    const account = codeAccount({
      name: 'Laptop',
      credential_id: null,
      models: current.models,
      runner: {
        billing: 'metered',
        provider: 'Sample',
        placement: 'paired',
        online: true,
        build_digest: 'a'.repeat(64)
      }
    });
    const other = codePool({
      kind: 'shared',
      id: 'other',
      account_ids: [account.id],
      runner_models: { [account.id]: ['small'] }
    });
    const save = vi.fn<(request: Request) => typeof current>(() => current);
    serve(routes({ [`PUT /api/v1/code/routes/${current.id}`]: save }));
    const { target } = mountWithState(
      RouteEditor,
      {
        current,
        projectId: current.project_id,
        pools: [
          codePool({
            kind: 'shared',
            account_ids: [account.id, 'disabled', 'different', 'included', 'unapproved', 'gemini'],
            runner_models: {
              [account.id]: current.models,
              disabled: current.models,
              different: ['other'],
              included: current.models,
              gemini: current.models
            }
          }),
          other
        ],
        accounts: [
          account,
          codeAccount({ ...account, id: 'unapproved' }),
          codeAccount({ ...account, id: 'gemini', adapter: 'magpie-gemini-' + 'a'.repeat(32) }),
          codeAccount({ ...account, id: 'outside' }),
          codeAccount({ ...account, id: 'disabled', enabled: false }),
          codeAccount({ ...account, id: 'different', models: ['other'] }),
          codeAccount({
            ...account,
            id: 'included',
            runner: { ...account.runner!, billing: 'included', placement: 'managed' }
          })
        ],
        providers: ['first', 'second'].map((id) => ({
          id,
          name: id,
          slots: [{ id: 'slot', name: 'Slot', allowed_models: [] }]
        })),
        allowed: true,
        onDraftChange: vi.fn(),
        onSaved: vi.fn(),
        onCancel: vi.fn()
      },
      { attach: true }
    );
    const select = (label: string) => findControl(target, label, HTMLSelectElement);
    expect(target.textContent).not.toContain('owner of a paired computer');
    findControl(target, 'Permit paid API targets').click();
    flushSync();
    for (const [label, model] of [
      ['Direct paid API', 'small'],
      ['Paid fallback', 'large']
    ]) {
      const provider = select(`${label} provider for ${model}`);
      setFieldValue(provider, 'first');
      const runner = select(`${label} runner for ${model}`);
      expect([...runner.options].map((option) => option.value)).toEqual(['', account.id]);
      expect(runner.value).toBe('');
      setFieldValue(runner, account.id);
      setFieldValue(provider, 'second');
      setFieldValue(select(`${label} credential slot for ${model}`), 'slot');
      expect(runner.value).toBe(account.id);
    }
    expect(target.textContent).toContain('owner of a paired computer');
    setFieldValue(select('Account pool'), other.id);
    expect(select('Direct paid API runner for small').selectedOptions[0].textContent).toContain('Laptop');
    expect(select('Paid fallback runner for large').selectedOptions[0].textContent).toContain('unavailable');
    clickButton(target, 'Save draft');
    expect(target.textContent).toContain('Choose an available metered runner');
    expect(save).not.toHaveBeenCalled();
    setFieldValue(select('Account pool'), current.pool_id);
    clickButton(target, 'Save draft');
    await eventually(() => expect(save).toHaveBeenCalledOnce());
    const paid = { provider_id: 'second', slot_id: 'slot', runner_id: account.id };
    expect(await save.mock.calls[0][0].json()).toMatchObject({
      paid_participation: true,
      paid_targets: { small: paid },
      paid_fallback_targets: { large: paid }
    });
  });

  it('lets a manager publish with a private metered runner only in its assigned personal pool', async () => {
    const current = codeRoute({
      models: ['small'],
      paid_participation: true,
      paid_targets: { small: { provider_id: 'provider', slot_id: 'slot' } }
    });
    const account = codeAccount({
      name: 'Private laptop',
      credential_id: null,
      models: current.models,
      runner: {
        billing: 'metered',
        provider: 'Sample',
        placement: 'paired',
        online: true,
        build_digest: 'a'.repeat(64)
      }
    });
    const personal = codePool({ id: 'personal', owner_user_id: 'developer', runner_models: {} });
    const other = codePool({ id: 'other', owner_user_id: 'another', account_ids: [], runner_models: {} });
    const save = vi.fn<(request: Request) => typeof current>(() => current);
    const list = vi.fn((request: Request) => {
      const params = new URL(request.url).searchParams;
      const assigned = params.get('project_id') === current.project_id && params.get('pool_id') === personal.id;
      return { items: assigned ? [account] : [] };
    });
    serve(
      routes({
        'GET /api/v1/code/accounts': list,
        [`PUT /api/v1/code/routes/${current.id}`]: save,
        [`POST /api/v1/code/routes/${current.id}/publish`]: current
      })
    );
    const { target } = mountWithState(
      RouteEditor,
      {
        current,
        projectId: current.project_id,
        pools: [codePool({ kind: 'shared', account_ids: [] }), personal, other],
        accounts: [],
        providers: [{ id: 'provider', name: 'Provider', slots: [{ id: 'slot', name: 'Slot', allowed_models: [] }] }],
        allowed: true,
        onDraftChange: vi.fn(),
        onSaved: vi.fn(),
        onCancel: vi.fn()
      },
      { attach: true }
    );
    const pool = findControl(target, 'Account pool', HTMLSelectElement);
    const runner = () => findControl(target, 'Direct paid API runner for small', HTMLSelectElement);
    expect(list).not.toHaveBeenCalled();
    setFieldValue(pool, personal.id);
    expect(submitButton(target)?.disabled).toBe(true);
    await eventually(() => expect(target.textContent).toContain(account.name));
    setFieldValue(runner(), account.id);
    expect(target.textContent).toContain('owner of a paired computer');
    setFieldValue(pool, other.id);
    await eventually(() => expect(submitButton(target)?.disabled).toBe(false));
    expect(target.textContent).not.toContain(account.name);
    expect(runner().selectedOptions[0].textContent).toContain('unavailable');
    clickButton(target, 'Save & publish');
    expect(target.textContent).toContain('Choose an available metered runner');
    expect(save).not.toHaveBeenCalled();
    setFieldValue(pool, personal.id);
    await eventually(() => expect(runner().selectedOptions[0].textContent).toContain(account.name));
    clickButton(target, 'Save & publish');
    await eventually(() => expect(save).toHaveBeenCalledOnce());
    expect(await save.mock.calls[0][0].json()).toMatchObject({
      pool_id: personal.id,
      paid_targets: { small: { runner_id: account.id } }
    });
  });

  it('offers only owned paired accounts for a new personal pool and drops them when switching to shared', async () => {
    const account = codeAccount({
      name: 'Laptop',
      credential_id: null,
      runner: {
        billing: 'included',
        placement: 'paired',
        provider: 'sample',
        online: true,
        build_digest: 'a'.repeat(64)
      }
    });
    const save = vi.fn<(request: Request) => ReturnType<typeof codePool>>(() => codePool());
    serve(
      routes({
        'GET /api/v1/code/plugin-runners': {
          items: [{ id: account.id, project_id: account.project_id, owner_id: 'owner', placement: 'paired' }]
        },
        'POST /api/v1/code/pools': save
      })
    );
    const { target } = mountWithState(
      PoolEditor,
      {
        projectId: account.project_id,
        accounts: [account, { ...account, id: 'other', name: 'Other laptop' }, codeAccount({ id: 'native' })],
        allowed: true,
        onDraftChange: vi.fn(),
        onSaved: vi.fn(),
        onCancel: vi.fn()
      },
      { attach: true }
    );
    await eventually(() => expect(target.textContent).toContain('Laptop'));
    expect(target.textContent).not.toContain('Other laptop');
    setFieldValue(findControl(target, 'Pool name'), 'Shared');
    target.querySelector<HTMLInputElement>(`input[value="${account.id}"]`)!.click();
    flushSync();
    expect(target.textContent).toContain('owner of a paired computer');
    setFieldValue(findControl(target, 'Pool access', HTMLSelectElement), 'shared');
    expect(target.textContent).not.toContain('Laptop');
    expect(target.textContent).toContain('Codex');
    submitForm(target);
    await eventually(() => expect(save).toHaveBeenCalledOnce());
    expect(await save.mock.calls[0][0].json()).toMatchObject({ kind: 'shared', account_ids: [] });
  });

  it('lets a shared pool remove an assigned runner without offering new paired accounts', async () => {
    const account = codeAccount({
      name: 'Approved',
      credential_id: null,
      runner: {
        billing: 'included',
        placement: 'paired',
        provider: 'sample',
        online: true,
        build_digest: 'a'.repeat(64)
      }
    });
    const current = codePool({ kind: 'shared', account_weights: { [account.id]: 2 } });
    const save = vi.fn<(request: Request) => typeof current>(() => current);
    serve(routes({ [`PUT /api/v1/code/pools/${current.id}`]: save }));
    const { target } = mountWithState(
      PoolEditor,
      {
        current,
        projectId: account.project_id,
        accounts: [account, { ...account, id: 'other', name: 'Unapproved' }],
        allowed: true,
        onDraftChange: vi.fn(),
        onSaved: vi.fn(),
        onCancel: vi.fn()
      },
      { attach: true }
    );
    expect(target.textContent).not.toContain('Unapproved');
    expect(findControl(target, 'Weight for Approved').value).toBe('2');
    target.querySelector<HTMLInputElement>(`input[value="${account.id}"]`)!.click();
    flushSync();
    submitForm(target);
    await eventually(() => expect(save).toHaveBeenCalledOnce());
    expect(await save.mock.calls[0][0].json()).toMatchObject({ account_ids: [], account_weights: {} });
  });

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
    const { target } = mountWithState(AccountEditor, {
      projectId: 'project',
      allowed: true,
      onDraftChange: vi.fn(),
      onSaved: vi.fn(async () => undefined),
      onCancel
    });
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
