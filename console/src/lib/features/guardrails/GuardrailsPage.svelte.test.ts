import { flushSync, tick } from 'svelte';
import { expect, it, onTestFinished, vi } from 'vitest';
import { json, managerMembership, problem, routes, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { clickButton, findButton, mountWithState, setFieldValue, submitForm } from '#test/mount.js';
import GuardrailsPage from './GuardrailsPage.svelte';
import type { TestDrawerMode } from './GuardrailTestDrawer.svelte';

const policyAttachment = (overrides: Record<string, string | number | null> = {}) => ({
  id: 'attachment',
  etag: 'version',
  scope: 'project',
  scope_id: 'project',
  policy_id: 'original',
  policy_revision_id: 'pinned',
  active_revision_id: 'next',
  order: 0,
  ...overrides
});

const original = {
  id: 'original',
  policy_id: 'original',
  name: 'Original',
  project_id: 'project',
  type: 'builtin.keywords',
  configuration: { words: ['restricted'] },
  timeout_ms: 1000,
  on_error: 'fail_closed',
  entries: [],
  revision: 1,
  revision_id: 'original-revision',
  etag: 'original-etag'
};
const other = { ...original, id: 'other', policy_id: 'other', name: 'Other', etag: 'other-etag' };

it('reports malformed configuration and saves after it is corrected', async () => {
  const writes = vi.fn();
  serve(
    routes({
      ...managerMembership,
      'POST /api/v1/guardrails': async (request) => {
        writes(await request.json());
        return original;
      }
    }),
    ['configure']
  );
  const { target } = mountWithState(GuardrailsPage, { tab: 'checks' });
  clickButton(target, 'New check');
  const field = target.querySelector<HTMLTextAreaElement>('textarea')!;
  setFieldValue(field, '{');

  submitForm(target);

  expect(target.querySelector('[role="alert"]:not(.field-error)')?.textContent).toContain('Enter valid JSON');
  expect(writes).not.toHaveBeenCalled();
  setFieldValue(field, '{"words":["restricted"]}');
  submitForm(target);
  await eventually(() =>
    expect(writes).toHaveBeenCalledExactlyOnceWith(
      expect.objectContaining({ configuration: { words: ['restricted'] } })
    )
  );
});

for (const editor of [
  { tab: 'checks', path: 'guardrails', create: 'New check', save: 'Save draft' },
  { tab: 'policies', path: 'guardrail-policies', create: 'New policy', save: 'Save policy draft' }
] as const) {
  it.each([
    'unchanged',
    'new',
    'existing',
    'same',
    'round-trip',
    'new-from-new',
    'same-untouched',
    'round-trip-untouched',
    'save-error',
    'save-error-new'
  ])(`preserves the %s editor after a delayed ${editor.tab} save`, async (destination) => {
    const pending = Promise.withResolvers<void>();
    const release = Promise.withResolvers<void>();
    const savedOriginal = vi.fn(() => original);
    const writes = vi.fn<(request: Request, body: { name: string }) => void>();
    serve(
      async (request) => {
        const path = new URL(request.url).pathname;
        if (request.method === 'GET') {
          if (path === '/api/v1/project-memberships')
            return json({ items: [{ id: 'project', name: 'Project', role: 'manager' }] });
          if (path === '/api/v1/guardrail-attachments') return json({ items: [] });
          return json({ items: [savedOriginal(), other] });
        }
        const body = (await request.json()) as { name: string };
        writes(request, body);
        if (writes.mock.calls.length === 1) {
          pending.resolve();
          await release.promise;
          if (destination.startsWith('save-error')) return json({ title: 'Save failed. Try again.', status: 500 }, 500);
        }
        const id = request.method === 'POST' ? 'created' : (path.split('/').at(-1) ?? '');
        if (id === 'original' && request.headers.get('If-Match') !== `"${savedOriginal().etag}"`)
          return json({ title: 'The guardrail changed. Reload before saving.', status: 412 }, 412);
        const saved = { ...original, ...body, id, policy_id: id, etag: `${id}-saved-etag`, revision: 2 };
        if (id === 'original') savedOriginal.mockReturnValue(saved);
        return json(saved);
      },
      ['configure']
    );
    onTestFinished(() => release.resolve());
    const { target } = mountWithState(GuardrailsPage, { tab: editor.tab });
    const button = (name: string) => {
      const found = findButton(target, name);
      if (!found) throw new Error(`Missing button ${name}`);
      return found;
    };
    const click = (name: string) => clickButton(target, name);
    const rename = (value: string) => {
      const input = target.querySelector('input');
      if (!input) throw new Error('Missing name input');
      setFieldValue(input, value);
    };
    const save = () => submitForm(target);
    await eventually(() => expect(button('Original')).toBeDefined());
    click('Original');
    if (destination === 'new-from-new') click(editor.create);
    rename('First save');
    const configuration = target.querySelector('textarea');
    if (configuration) {
      setFieldValue(configuration, '{"words":["secret"]}');
    }
    save();
    await pending.promise;
    if (destination === 'new' || destination === 'new-from-new' || destination === 'save-error-new')
      click(editor.create);
    if (destination === 'existing' || destination.startsWith('round-trip')) click('Other');
    if (destination.startsWith('same') || destination.startsWith('round-trip')) click('Original');
    if (!destination.endsWith('untouched')) rename('Current edits');
    release.resolve();
    await eventually(() => expect(button(editor.save).disabled).toBe(false));
    expect(target.querySelector('input')?.value).toBe(destination.endsWith('untouched') ? 'Original' : 'Current edits');
    if (destination.startsWith('save-error'))
      expect(target.querySelector('[role=alert]')?.textContent).toContain('Save failed');
    if (destination !== 'unchanged') expect(target.textContent).not.toMatch(/draft saved/i);
    save();
    await eventually(() => expect(writes).toHaveBeenCalledTimes(2));
    const [request, body] = writes.mock.calls[1];
    const newDestination = destination === 'new' || destination === 'new-from-new' || destination === 'save-error-new';
    const id = destination === 'existing' ? 'other' : 'original';
    expect(request.method).toBe(newDestination ? 'POST' : 'PUT');
    expect(new URL(request.url).pathname).toBe(`/api/v1/${editor.path}${newDestination ? '' : `/${id}`}`);
    const reselected = destination.startsWith('same') || destination.startsWith('round-trip');
    expect(request.headers.get('If-Match')).toBe(
      newDestination
        ? null
        : `"${id}${destination === 'existing' || reselected || destination === 'save-error' ? '' : '-saved'}-etag"`
    );
    expect(body.name).toBe(destination.endsWith('untouched') ? 'Original' : 'Current edits');
    await eventually(() => expect(button(editor.save).disabled).toBe(false));
    if (reselected) {
      expect(target.querySelector('[role=alert]')?.textContent).toContain('Reload before saving');
      expect(savedOriginal().name).toBe('First save');
      expect(target.querySelector('input')?.value).toBe(
        destination.endsWith('untouched') ? 'Original' : 'Current edits'
      );
      click('First save');
      expect(target.querySelector('input')?.value).toBe('First save');
      if (configuration) expect(target.querySelector('textarea')?.value).toContain('secret');
    }
    rename('Another edit');
    save();
    await eventually(() => expect(writes).toHaveBeenCalledTimes(3));
    expect(writes.mock.calls[2][0].headers.get('If-Match')).toBe(`"${newDestination ? 'created' : id}-saved-etag"`);
  });
}

it.each(['loaded', 'pending'])('retires %s inspected policy data when replacing an attachment', async (inspection) => {
  const writes = vi.fn();
  const pending = Promise.withResolvers<Response>();
  const reads = vi.fn();
  const oldPolicy = { name: 'Previous policy contents' };
  serve(
    (request) => {
      const path = new URL(request.url).pathname;
      if (request.method === 'PUT') {
        writes();
        return json({});
      }
      if (path.includes('/revisions/')) {
        reads(path);
        return path.endsWith('/next')
          ? json({ name: 'Replacement policy contents' })
          : inspection === 'pending'
            ? pending.promise
            : json(oldPolicy);
      }
      if (path === '/api/v1/guardrail-attachments')
        return json({
          items: [
            policyAttachment({
              etag: writes.mock.calls.length ? 'replaced' : 'original',
              policy_revision_id: writes.mock.calls.length ? 'next' : 'pinned'
            })
          ]
        });
      if (path === '/api/v1/guardrail-policies')
        return json({ items: [{ ...original, active_revision_id: 'next', retired_at: null }] });
      return json({ items: [] });
    },
    ['read', 'configure']
  );
  const { target } = mountWithState(GuardrailsPage, { tab: 'attachments' });
  const click = (label: string) => clickButton(target, label);
  await eventually(() => expect(target.textContent).toContain('Attached revision pinned'));
  click('Inspect pinned revision');
  await eventually(() => expect(reads).toHaveBeenCalledOnce());
  if (inspection === 'loaded') await eventually(() => expect(target.textContent).toContain(oldPolicy.name));
  const select = target.querySelector('select');
  expect(select).not.toBeNull();
  if (!select) return;
  setFieldValue(select, 'next');
  click('Replace attachment');
  click('Confirm replace attachment');
  await eventually(() => expect(target.textContent).toContain('Attached revision next'));
  pending.resolve(json(oldPolicy));
  await pending.promise;
  await eventually(() =>
    expect(
      [...target.querySelectorAll('button')].find((item) => item.textContent?.trim() === 'Inspect pinned revision')
        ?.disabled
    ).toBe(false)
  );
  expect(target.textContent).not.toContain(oldPolicy.name);
  click('Inspect pinned revision');
  await eventually(() => expect(target.textContent).toContain('Replacement policy contents'));
  expect(target.textContent).not.toContain(oldPolicy.name);
});

it.each(
  (['checks', 'policies'] as const).flatMap((tab) =>
    ['other', 'new', 'selected'].map((destination) => ({ tab, destination }))
  )
)('preserves the $destination $tab draft when retirement completes', async ({ tab, destination }) => {
  const retirement = Promise.withResolvers<Response>();
  const retired = vi.fn();
  const writes = vi.fn<(request: Request) => void>();
  const path = tab === 'checks' ? 'guardrails' : 'guardrail-policies';
  serve(
    (request) => {
      if (request.method === 'DELETE') {
        retired(new URL(request.url).pathname);
        return retirement.promise;
      }
      if (request.method !== 'GET') {
        writes(request);
        return json(other);
      }
      if (new URL(request.url).pathname === '/api/v1/project-memberships')
        return json({ items: [{ id: 'project', name: 'Project', role: 'manager' }] });
      if (new URL(request.url).pathname === `/api/v1/${path}`)
        return json({ items: [{ ...original, retired_at: retired.mock.calls.length ? 'retired' : null }, other] });
      return json({ items: [] });
    },
    ['read', 'configure']
  );
  onTestFinished(() => retirement.resolve(new Response(null, { status: 204 })));
  const { target } = mountWithState(GuardrailsPage, { tab });
  const button = (label: string) => findButton(target, label);
  const click = (label: string) => clickButton(target, label);
  await eventually(() => expect(button('Original')).toBeDefined());
  const kind = tab === 'checks' ? 'check' : 'policy';
  click(`Retire ${kind}`);
  click(`Confirm retire ${kind}`);
  await eventually(() => expect(retired).toHaveBeenCalledExactlyOnceWith(`/api/v1/${path}/original`));
  if (destination === 'selected') click('Original');
  if (destination === 'other') click('Other');
  if (destination === 'new') click(`New ${kind}`);
  const input = target.querySelector('form input');
  expect(input).toBeInstanceOf(HTMLInputElement);
  if (!(input instanceof HTMLInputElement)) return;
  setFieldValue(input, 'Unsaved draft');
  retirement.resolve(new Response(null, { status: 204 }));
  await eventually(() =>
    expect(button('Original')?.closest('tr')?.textContent?.toLowerCase()).not.toContain(`retire ${kind}`)
  );
  if (destination === 'selected') {
    expect(target.querySelector('form input')).toBeNull();
    return;
  }
  expect(target.querySelector<HTMLInputElement>('form input')?.value).toBe('Unsaved draft');
  submitForm(target);
  await eventually(() => expect(writes).toHaveBeenCalledOnce());
  expect(writes.mock.calls[0][0].method).toBe(destination === 'new' ? 'POST' : 'PUT');
  expect(new URL(writes.mock.calls[0][0].url).pathname).toBe(`/api/v1/${path}${destination === 'new' ? '' : '/other'}`);
});

it('recovers the check list when a failed load is retried', async () => {
  const reads = vi.fn();
  serve(
    routes({
      'GET /api/v1/guardrails': () => {
        reads();
        return reads.mock.calls.length === 1 ? problem(500, 'Inventory unavailable') : { items: [original] };
      }
    }),
    ['read']
  );
  const { target } = mountWithState(GuardrailsPage, { tab: 'checks' });
  await eventually(() => expect(target.querySelector('[role=alert]')?.textContent).toContain('Inventory unavailable'));
  clickButton(target, 'Retry');
  await eventually(() => expect(findButton(target, 'Original')).toBeDefined());
});

it('syncs structured keyword settings with Edit as JSON and preserves unknown properties', async () => {
  const writes = vi.fn();
  const customCheck = {
    ...original,
    configuration: { words: ['secret'], substrings: false, custom_meta: { keep: true } }
  };
  serve(
    routes({
      ...managerMembership,
      'GET /api/v1/guardrails': () => ({ items: [customCheck] }),
      'PUT /api/v1/guardrails/original': async (request) => {
        writes(await request.json());
        return customCheck;
      }
    }),
    ['read', 'configure']
  );
  const { target } = mountWithState(GuardrailsPage, { tab: 'checks' });
  await eventually(() => expect(findButton(target, 'Original')).toBeDefined());
  clickButton(target, 'Original');

  const addInput = target.querySelector<HTMLInputElement>('input[placeholder="Add a word and press Enter"]');
  expect(addInput).not.toBeNull();
  setFieldValue(addInput!, 'confidential');
  clickButton(target, 'Add');

  const jsonTextarea = target.querySelector<HTMLTextAreaElement>('textarea')!;
  expect(JSON.parse(jsonTextarea.value)).toEqual({
    words: ['secret', 'confidential'],
    substrings: false,
    custom_meta: { keep: true }
  });

  submitForm(target);
  await eventually(() =>
    expect(writes).toHaveBeenCalledExactlyOnceWith(
      expect.objectContaining({
        configuration: { words: ['secret', 'confidential'], substrings: false, custom_meta: { keep: true } }
      })
    )
  );
});

it('moves focus across blocked-word chips and to the word input when removing words', async () => {
  const keywordCheck = { ...original, configuration: { words: ['alpha', 'beta', 'gamma'] } };
  serve(routes({ ...managerMembership, 'GET /api/v1/guardrails': () => ({ items: [keywordCheck] }) }), [
    'read',
    'configure'
  ]);
  const { target } = mountWithState(GuardrailsPage, { tab: 'checks' }, { attach: true });
  await eventually(() => expect(findButton(target, 'Original')).toBeDefined());
  clickButton(target, 'Original');

  const wordInput = target.querySelector<HTMLInputElement>('input[placeholder="Add a word and press Enter"]')!;
  const removeAlpha = target.querySelector<HTMLButtonElement>('button[aria-label="Remove alpha"]')!;
  removeAlpha.focus();
  removeAlpha.click();
  await tick();
  expect(document.activeElement).toBe(target.querySelector('button[aria-label="Remove beta"]'));

  const removeGamma = target.querySelector<HTMLButtonElement>('button[aria-label="Remove gamma"]')!;
  removeGamma.focus();
  removeGamma.click();
  await tick();
  expect(document.activeElement).toBe(target.querySelector('button[aria-label="Remove beta"]'));

  const removeBeta = target.querySelector<HTMLButtonElement>('button[aria-label="Remove beta"]')!;
  removeBeta.focus();
  removeBeta.click();
  await tick();
  expect(document.activeElement).toBe(wordInput);
});

it('moves focus across regex rule remove buttons and to Add rule when empty', async () => {
  const regexCheck = {
    ...original,
    type: 'builtin.regex',
    configuration: {
      rules: [
        { id: 'rule_1', pattern: 'foo' },
        { id: 'rule_2', pattern: 'bar' }
      ]
    }
  };
  serve(routes({ ...managerMembership, 'GET /api/v1/guardrails': () => ({ items: [regexCheck] }) }), [
    'read',
    'configure'
  ]);
  const { target } = mountWithState(GuardrailsPage, { tab: 'checks' }, { attach: true });
  await eventually(() => expect(findButton(target, 'Original')).toBeDefined());
  clickButton(target, 'Original');

  const removeSecond = target.querySelector<HTMLButtonElement>('button[aria-label="Remove rule 2"]')!;
  removeSecond.focus();
  removeSecond.click();
  await tick();
  expect(document.activeElement).toBe(target.querySelector('button[aria-label="Remove rule 1"]'));

  const removeFirst = target.querySelector<HTMLButtonElement>('button[aria-label="Remove rule 1"]')!;
  removeFirst.focus();
  removeFirst.click();
  await tick();
  expect(document.activeElement).toBe(findButton(target, 'Add rule'));
});

it('renders plain-language check types in the table and grouped optgroup options in the dialog', async () => {
  const writes = vi.fn();
  serve(
    routes({
      ...managerMembership,
      'GET /api/v1/guardrails': () => ({
        items: [
          original,
          { ...other, id: 'pii-check', name: 'PII redactor', type: 'builtin.pii' },
          { ...other, id: 'ext-check', name: 'Lakera check', type: 'lakera' }
        ]
      }),
      'POST /api/v1/guardrails': async (request) => {
        writes(await request.json());
        return { ...original, id: 'created', type: 'builtin.pii' };
      }
    }),
    ['read', 'configure']
  );

  const { target } = mountWithState(GuardrailsPage, { tab: 'checks' });

  await eventually(() => {
    const rows = [...target.querySelectorAll('tbody tr')];
    expect(rows).toHaveLength(3);
  });

  const typeCells = [...target.querySelectorAll('tbody tr td:nth-child(2)')];
  expect(typeCells.map((cell) => cell.textContent?.trim())).toEqual(['Keyword match', 'PII detection', 'Lakera Guard']);
  expect(typeCells.every((cell) => cell.querySelector('code') === null)).toBe(true);
  const typeTrigger = typeCells[0].querySelector<HTMLButtonElement>('button[type="button"]')!;
  flushSync(() => typeTrigger.click());
  const typePanel = typeCells[0].querySelector(`#${typeTrigger.getAttribute('aria-controls')}`);
  expect(typePanel?.textContent).toContain('builtin.keywords');

  clickButton(target, 'New check');
  const typeSelect = [...target.querySelectorAll<HTMLSelectElement>('select')].find((select) =>
    select.querySelector('optgroup')
  );
  expect(typeSelect).toBeDefined();

  const optgroups = [...typeSelect!.querySelectorAll('optgroup')];
  expect(optgroups.map((group) => group.label)).toEqual([
    'Built-in checks',
    'Gateway and model checks',
    'External providers'
  ]);
  const piiOption = typeSelect!.querySelector<HTMLOptionElement>('option[value="builtin.pii"]');
  expect(piiOption?.textContent?.trim()).toBe('PII detection');

  const nameInput = target.querySelector<HTMLInputElement>('form input')!;
  setFieldValue(nameInput, 'PII guard');
  setFieldValue(typeSelect!, 'builtin.pii');
  submitForm(target);

  await eventually(() =>
    expect(writes).toHaveBeenCalledExactlyOnceWith(expect.objectContaining({ name: 'PII guard', type: 'builtin.pii' }))
  );
});

it('loads checks and policies in the Test guardrails drawer and compares selected targets side by side with error isolation', async () => {
  const compares = vi.fn();
  const checkOne = {
    ...original,
    id: 'check-1',
    name: 'Keyword blocker',
    type: 'builtin.keywords',
    revision: 2,
    revision_id: '00000000-0000-0000-0000-000000000011'
  };
  const checkTwo = {
    ...original,
    id: 'check-2',
    name: 'Lakera external',
    type: 'lakera',
    revision: 1,
    revision_id: '00000000-0000-0000-0000-000000000012'
  };
  const savedPolicy = {
    ...original,
    id: 'policy-1',
    policy_id: 'policy-1',
    name: 'Production input policy',
    revision: 3,
    revision_id: '00000000-0000-0000-0000-000000000021'
  };

  serve(
    routes({
      'GET /api/v1/guardrails': () => ({ items: [checkOne, checkTwo] }),
      'GET /api/v1/guardrail-policies': () => ({ items: [savedPolicy] }),
      'POST /api/v1/guardrails/compare': async (request) => {
        const body = await request.json();
        compares(body);
        return {
          results: [
            {
              guardrail_revision_id: checkOne.revision_id,
              action: 'redact',
              blocked: false,
              decisions: [
                {
                  guardrail_id: checkOne.id,
                  revision: checkOne.revision_id,
                  phase: 'input',
                  action: 'redact',
                  outcome: 'redacted',
                  categories: ['keywords'],
                  latency_ms: 3
                }
              ],
              segments: [{ id: 'text', role: 'user', text: 'hello [REDACTED]' }]
            },
            {
              guardrail_revision_id: checkTwo.revision_id,
              action: 'block',
              blocked: true,
              decisions: [
                {
                  guardrail_id: checkTwo.id,
                  revision: checkTwo.revision_id,
                  phase: 'input',
                  action: 'block',
                  outcome: 'failed_closed',
                  latency_ms: 502
                }
              ],
              segments: [{ id: 'text', role: 'user', text: 'hello restricted' }],
              error: 'Guardrail evaluation failed closed.'
            },
            {
              policy_revision_id: savedPolicy.revision_id,
              blocked: true,
              decisions: [
                {
                  guardrail_id: checkOne.id,
                  revision: checkOne.revision_id,
                  phase: 'input',
                  action: 'block',
                  outcome: 'blocked',
                  categories: ['policy.restricted'],
                  latency_ms: 5
                },
                {
                  guardrail_id: 'hidden-rbac-check-uuid',
                  revision: 'hidden-rbac-rev-uuid',
                  phase: 'input',
                  action: 'block',
                  outcome: 'allowed',
                  latency_ms: 2
                }
              ],
              segments: [{ id: 'text', role: 'user', text: 'hello restricted' }]
            }
          ]
        };
      }
    }),
    ['read', 'playground']
  );

  const { target } = mountWithState(GuardrailsPage, { tab: 'policies', initialTestMode: 'try' }, { attach: true });
  await eventually(() => {
    const dialog = target.querySelector('dialog[open]');
    expect(dialog).not.toBeNull();
    expect(dialog?.textContent).toContain('Keyword blocker');
    expect(dialog?.textContent).toContain('Production input policy');
  });

  const dialog = target.querySelector<HTMLDialogElement>('dialog[open]')!;

  // External endpoint warning is visible
  expect(dialog.textContent).toContain('External guardrails transmit sample text to their configured endpoints');

  // Select both standalone checks and the saved policy
  const checkboxes = [...dialog.querySelectorAll<HTMLInputElement>('input[type="checkbox"]')];
  expect(checkboxes).toHaveLength(3);
  for (const checkbox of checkboxes) {
    checkbox.click();
  }
  await tick();

  expect(dialog.textContent).toContain('3 / 8 selected');

  // Change the first standalone check's action to redact
  const actionSelect =
    dialog.querySelector<HTMLSelectElement>('select[aria-label="Action for Keyword blocker"]') ??
    [...dialog.querySelectorAll<HTMLSelectElement>('select')].find((select) =>
      select.closest('.target-row')?.textContent?.includes('Keyword blocker')
    );
  expect(actionSelect).toBeDefined();
  setFieldValue(actionSelect!, 'redact');

  const textarea = dialog.querySelector<HTMLTextAreaElement>('textarea')!;
  setFieldValue(textarea, 'hello restricted');
  submitForm(dialog);

  await eventually(() =>
    expect(compares).toHaveBeenCalledExactlyOnceWith({
      phase: 'input',
      segments: [{ id: 'text', role: 'user', text: 'hello restricted' }],
      targets: [
        { guardrail_revision_id: checkOne.revision_id, action: 'redact' },
        { guardrail_revision_id: checkTwo.revision_id, action: 'block' },
        { policy_revision_id: savedPolicy.revision_id }
      ]
    })
  );

  await eventually(() => {
    const cards = [...dialog.querySelectorAll('.compare-card')];
    expect(cards).toHaveLength(3);
    expect(cards[0].textContent).toContain('Keyword blocker');
    expect(cards[0].textContent).toContain('Input');
    expect(cards[0].textContent).toContain('Redacted');
    expect(cards[0].textContent).toContain('3 ms');
    expect(cards[0].textContent).toContain('keywords');
    expect(cards[0].textContent).toContain('hello [REDACTED]');

    expect(cards[1].textContent).toContain('Lakera external');
    expect(cards[1].textContent).toContain('502 ms');
    expect(cards[1].textContent).toContain('Guardrail evaluation failed closed.');

    expect(cards[2].textContent).toContain('Production input policy');
    expect(cards[2].textContent).toContain('Blocked');
    expect(cards[2].textContent).toContain('Restricted check');
    expect(cards[2].textContent).not.toContain('hidden-rbac-check-uuid');
    expect(cards[2].textContent).toContain('5 ms');
    expect(cards[2].textContent).toContain('policy.restricted');
  });
});

it('renders collapsible Credentials section on the Checks tab and opens it when requested', async () => {
  serve(
    routes({
      ...managerMembership,
      'GET /api/v1/guardrails': () => ({ items: [original] }),
      'GET /api/v1/guardrail-credentials': () => ({
        items: [{ id: 'cred-uuid-1', name: 'Lakera prod key', project_id: 'project' }]
      })
    }),
    ['read', 'configure']
  );

  const { target } = mountWithState(GuardrailsPage, { tab: 'checks', initialCredentialsOpen: true }, { attach: true });
  await eventually(() => {
    expect(target.textContent).toContain('Lakera prod key');
  });
  expect(target.textContent).not.toContain('cred-uuid-1');
});

it('opens the Test guardrails drawer pre-selected for a policy when clicking Try on a policy row', async () => {
  const savedPolicy = {
    ...original,
    id: 'policy-1',
    policy_id: 'policy-1',
    name: 'Production PII & Secrets',
    revision: 4,
    revision_id: 'pol-rev-4',
    active_revision_id: 'pol-rev-4'
  };
  serve(
    routes({
      'GET /api/v1/guardrails': () => ({ items: [original] }),
      'GET /api/v1/guardrail-policies': () => ({ items: [savedPolicy] })
    }),
    ['read', 'playground']
  );

  const { target } = mountWithState(GuardrailsPage, { tab: 'policies' }, { attach: true });
  await eventually(() => {
    expect(target.textContent).toContain('Production PII & Secrets');
  });
  clickButton(target, 'Try Production PII & Secrets');
  await eventually(() => {
    const dialog = target.querySelector('dialog[open]');
    expect(dialog).not.toBeNull();
    expect(dialog?.textContent).toContain('1 / 8 selected');
  });
});

it('opens the Test guardrails drawer pre-filled for a route when clicking Preview on an attachment card', async () => {
  const routeId = '00000000-0000-4000-8000-000000000022';
  serve(
    routes({
      'GET /api/v1/guardrail-attachments': () => ({
        items: [policyAttachment({ scope: 'route', scope_id: routeId, policy_revision_id: 'pol-rev-4' })]
      }),
      'GET /api/v1/guardrail-policies': () => ({
        items: [
          {
            ...original,
            policy_id: 'original',
            name: 'Production PII & Secrets',
            revision: 4,
            revision_id: 'pol-rev-4'
          }
        ]
      }),
      'GET /api/v1/routes': () => ({
        items: [
          {
            id: routeId,
            slug: 'prod-chat-gateway',
            project_id: 'project',
            state: 'active',
            latest_revision: { id: 'r1', revision: 1, operations: ['generation'], fidelity: { mode: 'transformed' } }
          }
        ]
      }),
      'GET /api/v1/api-keys': () => ({ items: [{ id: 'key-1', name: 'prod-checkout', project_id: 'project' }] })
    }),
    ['read']
  );

  const { target } = mountWithState(GuardrailsPage, { tab: 'attachments' }, { attach: true });
  await eventually(() => {
    expect(target.textContent).toContain('prod-chat-gateway');
  });
  clickButton(target, 'Preview prod-chat-gateway');
  await eventually(() => {
    const dialog = target.querySelector('dialog[open]');
    expect(dialog).not.toBeNull();
    const routeSelect = dialog?.querySelector<HTMLSelectElement>('select');
    expect(routeSelect?.value).toBe(routeId);
  });
});

it('re-opens the Test guardrails drawer on repeat initialTestMode navigation after closing and clearing', async () => {
  const onCloseTestDrawer = vi.fn();
  serve(
    routes({
      'GET /api/v1/guardrails': () => ({ items: [original] }),
      'GET /api/v1/guardrail-policies': () => ({ items: [original] }),
      'GET /api/v1/routes': () => ({ items: [] }),
      'GET /api/v1/api-keys': () => ({ items: [] }),
      'GET /api/v1/operation-dialects': () => ({ items: [] })
    }),
    ['read', 'playground']
  );

  const props = $state<{ tab: 'policies'; initialTestMode: TestDrawerMode | null; onCloseTestDrawer: () => void }>({
    tab: 'policies',
    initialTestMode: 'preview',
    onCloseTestDrawer
  });

  const { target } = mountWithState(GuardrailsPage, props, { attach: true });

  const closeDrawer = () => {
    const closeButton = target.querySelector<HTMLButtonElement>('dialog[open] button[aria-label="Close"]');
    expect(closeButton).not.toBeNull();
    closeButton!.click();
    flushSync();
  };

  await eventually(() => {
    expect(target.querySelector('dialog[open]')).not.toBeNull();
  });

  closeDrawer();
  await eventually(() => {
    expect(target.querySelector('dialog[open]')).toBeNull();
  });
  expect(onCloseTestDrawer).toHaveBeenCalledOnce();

  // Simulate navigating back to /guardrails/policies (clearing ?test=preview)
  props.initialTestMode = null;
  flushSync();
  expect(target.querySelector('dialog[open]')).toBeNull();

  // Simulate navigating again to /guardrails/preview -> /guardrails/policies?test=preview
  props.initialTestMode = 'preview';
  flushSync();
  await eventually(() => {
    expect(target.querySelector('dialog[open]')).not.toBeNull();
  });

  // Closing again notifies parent, and manually opening/closing without initialTestMode does not
  closeDrawer();
  await eventually(() => {
    expect(target.querySelector('dialog[open]')).toBeNull();
  });
  expect(onCloseTestDrawer).toHaveBeenCalledTimes(2);

  props.initialTestMode = null;
  flushSync();
  clickButton(target, 'Test guardrails');
  await eventually(() => {
    expect(target.querySelector('dialog[open]')).not.toBeNull();
  });
  closeDrawer();
  await eventually(() => {
    expect(target.querySelector('dialog[open]')).toBeNull();
  });
  expect(onCloseTestDrawer).toHaveBeenCalledTimes(2);
});

it('provisions missing checks from a starter policy template, reuses ready checks, and opens a pre-filled policy draft', async () => {
  const createdChecks: Record<string, unknown>[] = [];
  const activatedIds: string[] = [];
  const savedPolicies: Record<string, unknown>[] = [];
  const existingStrictPii = {
    ...original,
    id: 'existing-strict-pii',
    project_id: 'project',
    name: 'strict pii check',
    type: 'builtin.pii',
    configuration: {
      categories: ['pii.email', 'pii.phone', 'pii.payment_card', 'pii.iban', 'pii.us_ssn', 'pii.ip_address']
    },
    revision: 1,
    revision_id: 'strict-pii-rev-1',
    active_revision_id: 'strict-pii-rev-1',
    retired_at: null,
    etag: 'strict-etag'
  };
  let definitionsList: Record<string, unknown>[] = [existingStrictPii];

  serve(
    routes({
      ...managerMembership,
      'GET /api/v1/guardrails': () => ({ items: definitionsList }),
      'GET /api/v1/guardrail-policies': () => ({ items: [] }),
      'POST /api/v1/guardrails': async (request) => {
        const body = (await request.json()) as Record<string, unknown>;
        createdChecks.push(body);
        const created = {
          ...original,
          id: 'created-secret-check',
          project_id: String(body.project_id),
          name: String(body.name),
          type: String(body.type),
          configuration: body.configuration,
          revision: 1,
          revision_id: 'secret-rev-1',
          active_revision_id: null,
          retired_at: null,
          etag: 'secret-etag'
        };
        definitionsList = [...definitionsList, created];
        return created;
      },
      'POST /api/v1/guardrails/created-secret-check/activate': () => {
        activatedIds.push('created-secret-check');
        definitionsList = definitionsList.map((item) =>
          item.id === 'created-secret-check' ? { ...item, active_revision_id: 'secret-rev-1' } : item
        );
        return new Response(null, { status: 204 });
      },
      'POST /api/v1/guardrail-policies': async (request) => {
        const body = (await request.json()) as Record<string, unknown>;
        savedPolicies.push(body);
        return {
          ...original,
          policy_id: 'new-dlp-policy',
          name: String(body.name),
          project_id: String(body.project_id),
          entries: body.entries,
          revision: 1,
          revision_id: 'new-dlp-rev-1',
          etag: 'new-dlp-etag'
        };
      }
    }),
    ['read', 'configure']
  );

  const { target } = mountWithState(GuardrailsPage, { tab: 'policies' }, { attach: true });

  await eventually(() => {
    expect(target.textContent).toContain('No policies yet');
    expect(findButton(target, 'Use template')).toBeDefined();
  });

  // Both toolbar and empty state render Use template
  const useTemplateButtons = [...target.querySelectorAll('button')].filter(
    (button) => button.textContent?.trim() === 'Use template'
  );
  expect(useTemplateButtons).toHaveLength(2);

  useTemplateButtons[1].click();
  flushSync();

  await eventually(() => {
    const dialog = target.querySelector<HTMLDialogElement>('dialog[open]');
    expect(dialog).not.toBeNull();
    expect(dialog?.textContent).toContain('Policy templates');
    const card = [...(dialog?.querySelectorAll('article') ?? [])].find((item) =>
      item.textContent?.includes('Full data-loss prevention')
    );
    const badges = [...(card?.querySelectorAll('.badge') ?? [])].map((badge) => badge.textContent?.trim());
    expect(badges).toEqual(['Ready', 'Will create']);
  });

  const drawer = target.querySelector<HTMLDialogElement>('dialog[open]')!;
  const fullDlpCard = [...drawer.querySelectorAll('article')].find((card) =>
    card.textContent?.includes('Full data-loss prevention')
  )!;
  expect(fullDlpCard).toBeDefined();

  clickButton(fullDlpCard, 'Use template Full data-loss prevention');

  await eventually(() => {
    const dialog = target.querySelector<HTMLDialogElement>('dialog[open]');
    expect(dialog?.querySelector('h2')?.textContent).toBe('New policy');
  });

  // Only the missing Secret leak check was created and activated; Strict PII check was reused
  expect(createdChecks).toHaveLength(1);
  expect(createdChecks[0]).toMatchObject({ name: 'Secret leak check', type: 'builtin.secrets', project_id: 'project' });
  expect(activatedIds).toEqual(['created-secret-check']);

  // Policy dialog is pre-filled and submits as a new policy (POST)
  const policyDialog = target.querySelector<HTMLDialogElement>('dialog[open]')!;
  expect(policyDialog.querySelector<HTMLInputElement>('input')?.value).toBe('Full data-loss prevention');
  expect(policyDialog.querySelectorAll('li.entry')).toHaveLength(4);

  submitForm(policyDialog);
  await eventually(() => expect(savedPolicies).toHaveLength(1));
  expect(savedPolicies[0]).toMatchObject({
    name: 'Full data-loss prevention',
    project_id: 'project',
    entries: [
      { guardrail_id: 'existing-strict-pii', revision_id: 'strict-pii-rev-1', phase: 'input', action: 'redact' },
      { guardrail_id: 'existing-strict-pii', revision_id: 'strict-pii-rev-1', phase: 'output', action: 'redact' },
      { guardrail_id: 'created-secret-check', revision_id: 'secret-rev-1', phase: 'input', action: 'block' },
      { guardrail_id: 'created-secret-check', revision_id: 'secret-rev-1', phase: 'output', action: 'block' }
    ]
  });
});

it('refreshes definitions after a mid-flight template creation failure so retry reuses already-created checks', async () => {
  const createdNames: string[] = [];
  let definitionsList: Record<string, unknown>[] = [];
  let failSecondCheck = true;

  serve(
    routes({
      ...managerMembership,
      'GET /api/v1/guardrails': () => ({ items: definitionsList }),
      'GET /api/v1/guardrail-policies': () => ({ items: [] }),
      'POST /api/v1/guardrails': async (request) => {
        const body = (await request.json()) as {
          name: string;
          type: string;
          project_id: string;
          configuration: Record<string, unknown>;
        };
        if (body.name === 'Code execution' && failSecondCheck) {
          failSecondCheck = false;
          return problem(500, 'Code execution check could not be saved.');
        }
        createdNames.push(body.name);
        const id = body.name === 'Restricted tools' ? 'tools-check-id' : 'code-exec-id';
        const created = {
          ...original,
          id,
          project_id: body.project_id,
          name: body.name,
          type: body.type,
          configuration: body.configuration,
          revision: 1,
          revision_id: `${id}-rev`,
          active_revision_id: null,
          retired_at: null,
          etag: `${id}-etag`
        };
        definitionsList = [...definitionsList, created];
        return created;
      },
      'POST /api/v1/guardrails/tools-check-id/activate': () => new Response(null, { status: 204 }),
      'POST /api/v1/guardrails/code-exec-id/activate': () => new Response(null, { status: 204 })
    }),
    ['read', 'configure']
  );

  const { target } = mountWithState(GuardrailsPage, { tab: 'policies' }, { attach: true });
  await eventually(() => expect(findButton(target, 'Use template')?.disabled).toBe(false));

  clickButton(target, 'Use template');
  await eventually(() => {
    const dialog = target.querySelector('dialog[open]');
    expect(dialog?.textContent).toContain('Agent tool guard');
    expect(dialog?.querySelector<HTMLSelectElement>('select')?.value).toBe('project');
  });

  const drawer = target.querySelector<HTMLDialogElement>('dialog[open]')!;
  const agentCard = [...drawer.querySelectorAll('article')].find((card) =>
    card.textContent?.includes('Agent tool guard')
  )!;

  clickButton(agentCard, 'Use template Agent tool guard');

  // Mid-flight failure surfaces in FormErrorSummary and refreshes definitions so first check flips to Ready
  await eventually(() => {
    expect(drawer.querySelector('[role="alert"]')?.textContent).toContain('Code execution check could not be saved.');
    const badges = [...agentCard.querySelectorAll('.badge')].map((badge) => badge.textContent?.trim());
    expect(badges).toEqual(['Ready', 'Will create']);
  });
  expect(createdNames).toEqual(['Restricted tools']);

  // Retrying creates only the remaining check and opens the pre-filled policy dialog
  clickButton(agentCard, 'Use template Agent tool guard');
  await eventually(() => {
    const dialog = target.querySelector<HTMLDialogElement>('dialog[open]');
    expect(dialog?.querySelector('h2')?.textContent).toBe('New policy');
    expect(dialog?.querySelector<HTMLInputElement>('input')?.value).toBe('Agent tool guard');
  });
  expect(createdNames).toEqual(['Restricted tools', 'Code execution']);
});

it('hides template actions for read-only users and disables provisioning when no writable projects exist', async () => {
  serve(
    routes({
      'GET /api/v1/guardrails': () => ({ items: [] }),
      'GET /api/v1/guardrail-policies': () => ({ items: [] })
    }),
    ['read']
  );

  const readOnly = mountWithState(GuardrailsPage, { tab: 'policies' }, { attach: true });
  await eventually(() => expect(readOnly.target.textContent).toContain('No policies yet'));
  expect(findButton(readOnly.target, 'Use template')).toBeUndefined();
  expect(findButton(readOnly.target, 'New policy')).toBeUndefined();

  // Now mount as an editor with no projects available
  serve(
    routes({
      'GET /api/v1/project-memberships': { items: [] },
      'GET /api/v1/guardrails': () => ({ items: [] }),
      'GET /api/v1/guardrail-policies': () => ({ items: [] })
    }),
    ['read', 'configure']
  );

  const noProjects = mountWithState(GuardrailsPage, { tab: 'policies' }, { attach: true });
  await eventually(() => expect(findButton(noProjects.target, 'Use template')?.disabled).toBe(false));
  clickButton(noProjects.target, 'Use template');

  await eventually(() => {
    const dialog = noProjects.target.querySelector<HTMLDialogElement>('dialog[open]');
    expect(dialog?.textContent).toContain('No project exists yet');
    const templateButtons = [...(dialog?.querySelectorAll('article button') ?? [])];
    expect(templateButtons.length).toBe(5);
    expect(templateButtons.every((button) => (button as HTMLButtonElement).disabled)).toBe(true);
  });
});

for (const editor of [
  {
    tab: 'policies',
    path: 'guardrail-policies',
    saveLabel: 'Save policy draft',
    activateLabel: () => 'Activate revision',
    noticeText: 'Unsaved changes. Save the policy draft to create a new revision before activating.'
  },
  {
    tab: 'checks',
    path: 'guardrails',
    saveLabel: 'Save draft',
    activateLabel: (revision: number) => `Activate revision ${revision}`,
    noticeText: 'Unsaved changes. Save the draft to create a new revision before activating.'
  }
] as const) {
  it(`gates ${editor.tab} revision activation while dirty and closes through Dialog on clean activation`, async () => {
    const activations = vi.fn<(body: { revision_id: string }) => void>();
    let current = { ...original, revision: 1, revision_id: 'rev-1', etag: 'etag-1' };
    serve(
      routes({
        ...managerMembership,
        [`GET /api/v1/${editor.path}`]: () => ({ items: [current] }),
        [`GET /api/v1/${editor.path === 'guardrails' ? 'guardrail-policies' : 'guardrails'}`]: () => ({ items: [] }),
        [`PUT /api/v1/${editor.path}/original`]: async (request) => {
          const body = (await request.json()) as { name: string };
          current = { ...current, name: body.name, revision: 2, revision_id: 'rev-2', etag: 'etag-2' };
          return current;
        },
        [`POST /api/v1/${editor.path}/original/activate`]: async (request) => {
          activations((await request.json()) as { revision_id: string });
          return new Response(null, { status: 204 });
        }
      }),
      ['read', 'configure']
    );

    const closeSpy = vi.spyOn(HTMLDialogElement.prototype, 'close');
    onTestFinished(() => closeSpy.mockRestore());

    const { target } = mountWithState(GuardrailsPage, { tab: editor.tab }, { attach: true });
    await eventually(() => expect(findButton(target, 'Original')).toBeDefined());
    clickButton(target, 'Original');

    const dialog = target.querySelector<HTMLDialogElement>('dialog[open]')!;
    expect(dialog).not.toBeNull();

    // Clean state: activate button is enabled and no notice is shown
    const activateBeforeEdit = findButton(dialog, editor.activateLabel(1))!;
    expect(activateBeforeEdit.disabled).toBe(false);
    expect(activateBeforeEdit.getAttribute('aria-describedby')).toBeNull();
    expect(dialog.textContent).not.toContain(editor.noticeText);

    // Edit name -> dirty state disables activate button and links inline notice via aria-describedby
    const nameInput = dialog.querySelector<HTMLInputElement>('input')!;
    setFieldValue(nameInput, 'Updated name');
    flushSync();

    const activateWhileDirty = findButton(dialog, editor.activateLabel(1))!;
    expect(activateWhileDirty.disabled).toBe(true);
    const describedBy = activateWhileDirty.getAttribute('aria-describedby');
    expect(describedBy).toBeTruthy();
    const noticeEl = describedBy ? dialog.querySelector(`#${CSS.escape(describedBy)}`) : null;
    expect(noticeEl?.textContent).toContain(editor.noticeText);
    expect(noticeEl?.querySelector('.callout.warning')).not.toBeNull();
    expect(activations).not.toHaveBeenCalled();

    // Save draft -> clears dirty, hides notice, updates selected revision, re-enables activate button
    submitForm(dialog);
    await eventually(() => {
      const activateAfterSave = findButton(dialog, editor.activateLabel(2));
      expect(activateAfterSave).toBeDefined();
      expect(activateAfterSave?.disabled).toBe(false);
      expect(activateAfterSave?.getAttribute('aria-describedby')).toBeNull();
      expect(dialog.textContent).not.toContain(editor.noticeText);
    });

    // Activating the clean revision sends rev-2 and closes through Dialog's close handler
    clickButton(dialog, editor.activateLabel(2));
    await eventually(() => {
      expect(activations).toHaveBeenCalledExactlyOnceWith({ revision_id: 'rev-2' });
      expect(closeSpy).toHaveBeenCalled();
      expect(target.querySelector('dialog[open]')).toBeNull();
    });
  });
}

it('confirms before clearing policy entries when switching projects on a new policy draft', async () => {
  const defA = {
    ...original,
    id: 'def-a',
    name: 'Check A',
    project_id: 'project-a',
    revision: 1,
    revision_id: 'rev-a'
  };
  const defB = {
    ...original,
    id: 'def-b',
    name: 'Check B',
    project_id: 'project-b',
    revision: 1,
    revision_id: 'rev-b'
  };
  serve(
    routes({
      'GET /api/v1/project-memberships': {
        items: [
          { id: 'project-a', name: 'Project A', role: 'manager' },
          { id: 'project-b', name: 'Project B', role: 'manager' }
        ]
      },
      'GET /api/v1/guardrails': () => ({ items: [defA, defB] }),
      'GET /api/v1/guardrail-policies': () => ({ items: [] })
    }),
    ['read', 'configure']
  );

  const { target } = mountWithState(GuardrailsPage, { tab: 'policies' }, { attach: true });
  await eventually(() => expect(findButton(target, 'New policy')?.disabled).toBe(false));
  clickButton(target, 'New policy');

  await eventually(() => {
    const select = target.querySelector<HTMLSelectElement>('dialog[open] select');
    expect(select?.options.length).toBe(3);
  });

  const policyDialog = target.querySelector<HTMLDialogElement>('dialog[open]')!;
  const projectSelect = policyDialog.querySelector<HTMLSelectElement>('select')!;

  // Switching projects when entries are empty updates immediately without ConfirmDialog
  setFieldValue(projectSelect, 'project-a');
  expect(projectSelect.value).toBe('project-a');
  expect(target.querySelectorAll('dialog[open]')).toHaveLength(1);

  setFieldValue(projectSelect, 'project-b');
  expect(projectSelect.value).toBe('project-b');
  expect(target.querySelectorAll('dialog[open]')).toHaveLength(1);

  // Switch back to project-a and add an entry
  setFieldValue(projectSelect, 'project-a');
  clickButton(policyDialog, 'Add guardrail');
  const entrySelect = policyDialog.querySelector<HTMLSelectElement>('li.entry select')!;
  setFieldValue(entrySelect, 'def-a');
  expect(entrySelect.value).toBe('def-a');

  // Switching to project-b with entries opens ConfirmDialog; Cancel restores prior project and entries
  setFieldValue(projectSelect, 'project-b');
  await eventually(() => expect(target.querySelectorAll('dialog[open]')).toHaveLength(2));
  const confirmDialog = [...target.querySelectorAll<HTMLDialogElement>('dialog[open]')][1];
  expect(confirmDialog.textContent).toContain('Change project and clear guardrails?');
  expect(projectSelect.value).toBe('project-a');

  clickButton(confirmDialog, 'Cancel');
  await eventually(() => expect(target.querySelectorAll('dialog[open]')).toHaveLength(1));
  expect(projectSelect.value).toBe('project-a');
  expect(policyDialog.querySelectorAll('li.entry')).toHaveLength(1);
  expect(policyDialog.querySelector<HTMLSelectElement>('li.entry select')?.value).toBe('def-a');

  // Switching again and confirming clears entries and applies the new project
  setFieldValue(projectSelect, 'project-b');
  await eventually(() => expect(target.querySelectorAll('dialog[open]')).toHaveLength(2));
  const confirmAgain = [...target.querySelectorAll<HTMLDialogElement>('dialog[open]')][1];
  clickButton(confirmAgain, 'Clear entries and switch');
  await eventually(() => expect(target.querySelectorAll('dialog[open]')).toHaveLength(1));
  expect(projectSelect.value).toBe('project-b');
  expect(policyDialog.querySelectorAll('li.entry')).toHaveLength(0);
});

it('blocks policy submission when an entry references a guardrail outside the selected project', async () => {
  const writes = vi.fn();
  const defA = {
    ...original,
    id: 'def-a',
    name: 'Check A',
    project_id: 'project-a',
    revision: 1,
    revision_id: 'rev-a'
  };
  const defB = {
    ...original,
    id: 'def-b',
    name: 'Check B',
    project_id: 'project-b',
    revision: 1,
    revision_id: 'rev-b'
  };
  const mismatchedPolicy = {
    ...original,
    policy_id: 'mismatched',
    name: 'Mismatched policy',
    project_id: 'project-b',
    entries: [
      { guardrail_id: 'def-a', revision_id: 'rev-a', phase: 'input', action: 'block', monitor: false, mandatory: true }
    ]
  };
  serve(
    routes({
      'GET /api/v1/project-memberships': {
        items: [
          { id: 'project-a', name: 'Project A', role: 'manager' },
          { id: 'project-b', name: 'Project B', role: 'manager' }
        ]
      },
      'GET /api/v1/guardrails': () => ({ items: [defA, defB] }),
      'GET /api/v1/guardrail-policies': () => ({ items: [mismatchedPolicy] }),
      'PUT /api/v1/guardrail-policies/mismatched': async (request) => {
        writes(await request.json());
        return mismatchedPolicy;
      }
    }),
    ['read', 'configure']
  );

  const { target } = mountWithState(GuardrailsPage, { tab: 'policies' }, { attach: true });
  await eventually(() => expect(findButton(target, 'Mismatched policy')).toBeDefined());
  clickButton(target, 'Mismatched policy');

  const dialog = target.querySelector<HTMLDialogElement>('dialog[open]')!;
  submitForm(dialog);
  await tick();

  expect(dialog.querySelector('[role="alert"]')?.textContent).toContain('selected project');
  expect(writes).not.toHaveBeenCalled();
});
