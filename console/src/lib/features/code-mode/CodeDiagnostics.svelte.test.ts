import { expect, it } from 'vitest';
import { json, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { findButton, mountWithState } from '#test/mount.js';
import CodeDiagnostics from './CodeDiagnostics.svelte';

function attempt(id: string) {
  return {
    id,
    account_id: 'account',
    operation: 'responses',
    model: 'fixture-model',
    state: 'settled',
    route_id: 'route',
    route_revision_id: 'revision',
    api_key_id: 'key',
    created_at: '2026-01-01T00:00:00Z'
  };
}

function decision(id: string) {
  return {
    attempt_id: id,
    chosen_account_id: `chosen-${id}`,
    reason: 'chosen',
    skipped: []
  };
}

function binding(id: string) {
  return {
    id,
    root_id: id,
    conversation: `conversation-${id}`,
    account_id: 'account',
    principal: 'principal',
    pins: [],
    route_id: 'route',
    api_key_id: 'key',
    created_at: '2026-01-01T00:00:00Z'
  };
}

function render() {
  return mountWithState(
    CodeDiagnostics,
    { projectId: 'project', kind: 'attempts', allowed: false },
    {
      configureClient: (client) =>
        client.setDefaultOptions({ queries: { retry: false } })
    }
  ).target;
}

it('loads the displayed page of decisions in one request', async () => {
  const requested: string[] = [];
  serve((request) => {
    const url = new URL(request.url);
    if (url.pathname === '/api/v1/code/attempts') {
      return url.searchParams.has('cursor')
        ? json({ items: [attempt('third')], next_cursor: null })
        : json({
            items: [attempt('first'), attempt('second')],
            next_cursor: 'next'
          });
    }
    if (url.pathname === '/api/v1/code/accounts') return json({ items: [] });
    if (url.pathname === '/api/v1/code/decisions') {
      const ids = url.searchParams.get('attempt_ids') ?? '';
      requested.push(ids);
      return json({
        items: ids
          .split(',')
          .filter((id) => id !== 'second')
          .map(decision)
      });
    }
    return json({ title: 'Unexpected request', status: 404 }, 404);
  });
  const target = render();
  await eventually(() => {
    expect(target.textContent).toContain('chosen-first');
    expect(target.textContent).toContain(
      'No decision recorded for this attempt'
    );
  });
  expect(requested).toEqual(['first,second']);
  const next = findButton(target, 'Next');
  expect(next).toBeDefined();
  next?.click();
  await eventually(() => expect(target.textContent).toContain('chosen-third'));
  expect(requested).toEqual(['first,second', 'third']);
});

it('never reports a failed decision lookup as no decision', async () => {
  serve((request) => {
    const url = new URL(request.url);
    if (url.pathname === '/api/v1/code/attempts')
      return json({ items: [attempt('first'), attempt('second')] });
    if (url.pathname === '/api/v1/code/accounts') return json({ items: [] });
    if (url.pathname === '/api/v1/code/decisions')
      return json({ title: 'Decision lookup failed', status: 503 }, 503);
    return json({ title: 'Unexpected request', status: 404 }, 404);
  });
  const target = render();
  await eventually(() =>
    expect(target.textContent?.match(/Decision lookup failed/g)).toHaveLength(2)
  );
  expect(target.textContent).not.toContain(
    'No decision recorded for this attempt'
  );
});

it('keeps trees on screen but unretirable while the next page loads', async () => {
  const held = Promise.withResolvers<Response>();
  serve((request) => {
    const url = new URL(request.url);
    if (url.pathname !== '/api/v1/code/bindings')
      return json({ title: 'Unexpected request', status: 404 }, 404);
    return url.searchParams.has('cursor')
      ? held.promise
      : json({ items: [binding('first')], next_cursor: 'next' });
  });
  const { target } = mountWithState(CodeDiagnostics, {
    projectId: 'project',
    kind: 'bindings',
    allowed: true
  });
  await eventually(() =>
    expect(target.textContent).toContain('conversation-first')
  );
  findButton(target, 'Next')?.click();
  await eventually(() =>
    expect(findButton(target, 'Next')?.disabled).toBe(true)
  );
  expect(target.textContent).toContain('conversation-first');
  expect(findButton(target, 'Retire tree')?.disabled).toBe(true);

  held.resolve(json({ items: [binding('second')] }));
  await eventually(() =>
    expect(target.textContent).toContain('conversation-second')
  );
  expect(target.textContent).not.toContain('conversation-first');
  expect(findButton(target, 'Retire tree')?.disabled).toBe(false);
});

it('loads account filter choices even when displayed attempts are paid-only', async () => {
  serve((request) => {
    const url = new URL(request.url);
    if (url.pathname === '/api/v1/code/attempts') {
      return json({
        items: [
          {
            ...attempt('paid-only'),
            account_id: null,
            paid_provider_id: 'paid-provider-1'
          }
        ]
      });
    }
    if (url.pathname === '/api/v1/code/accounts') {
      return json({
        items: [{ id: 'acc-1', name: 'Personal Codex' }]
      });
    }
    if (url.pathname === '/api/v1/code/routes') return json({ items: [] });
    return json({ items: [] });
  });
  const target = render();
  await eventually(() => {
    const options = Array.from(
      target.querySelectorAll<HTMLOptionElement>('#code-filter-account option')
    ).map((option) => option.textContent?.trim());
    expect(options).toContain('Personal Codex');
  });
});

it('opens attempts filtered by full binding ID from a binding card', async () => {
  const fullId = '11111111-2222-3333-4444-555555555555';
  const requestedBindings: string[] = [];
  serve((request) => {
    const url = new URL(request.url);
    if (url.pathname === '/api/v1/code/bindings') {
      return json({ items: [binding(fullId)] });
    }
    if (url.pathname === '/api/v1/code/attempts') {
      requestedBindings.push(url.searchParams.get('binding_id') ?? '');
      return json({ items: [attempt('att-1')] });
    }
    return json({ items: [] });
  });
  const { target } = mountWithState(CodeDiagnostics, {
    projectId: 'project',
    kind: 'bindings',
    allowed: false
  });
  await eventually(() =>
    expect(findButton(target, 'View attempts')).toBeDefined()
  );
  expect(
    target.querySelector('button[aria-label="Copy binding ID"]')
  ).not.toBeNull();
  findButton(target, 'View attempts')?.click();
  await eventually(() => expect(requestedBindings).toEqual([fullId]));
});

it('exposes full end-user digest copy and filter actions on refusal cards', async () => {
  const fullDigest = 'a'.repeat(64);
  const requestedDigests: (string | null)[] = [];
  serve((request) => {
    const url = new URL(request.url);
    if (url.pathname === '/api/v1/code/refusals') {
      requestedDigests.push(url.searchParams.get('end_user_digest'));
      return json({
        items: [
          {
            id: 'ref-1',
            code: 'code_budget_exceeded',
            occurred_at: '2026-01-01T00:00:00Z',
            route_id: 'route-1',
            api_key_id: 'key-1',
            end_user_digest: fullDigest
          }
        ]
      });
    }
    return json({ items: [] });
  });
  const { target } = mountWithState(CodeDiagnostics, {
    projectId: 'project',
    kind: 'refusals',
    allowed: false
  });
  await eventually(() =>
    expect(
      target.querySelector('button[aria-label="Copy end-user digest"]')
    ).not.toBeNull()
  );
  findButton(target, 'Filter')?.click();
  await eventually(() => expect(requestedDigests).toContain(fullDigest));
});
