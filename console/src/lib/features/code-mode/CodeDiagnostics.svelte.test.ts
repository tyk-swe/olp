import { expect, it } from 'vitest';
import { json, problem, routes, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { findButton, findControl, mountWithState } from '#test/mount.js';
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
  return { attempt_id: id, chosen_account_id: `chosen-${id}`, reason: 'chosen', skipped: [] };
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
    { configureClient: (client) => client.setDefaultOptions({ queries: { retry: false } }) }
  ).target;
}

it('loads the displayed page of decisions in one request', async () => {
  const requested: string[] = [];
  serve(
    routes({
      'GET /api/v1/code/attempts': (request) =>
        new URL(request.url).searchParams.has('cursor')
          ? { items: [attempt('third')], next_cursor: null }
          : { items: [attempt('first'), attempt('second')], next_cursor: 'next' },
      'GET /api/v1/code/decisions': (request) => {
        const ids = new URL(request.url).searchParams.get('attempt_ids') ?? '';
        requested.push(ids);
        return {
          items: ids
            .split(',')
            .filter((id) => id !== 'second')
            .map(decision)
        };
      }
    })
  );
  const target = render();
  await eventually(() => {
    expect(target.textContent).toContain('chosen-first');
    expect(target.textContent).toContain('No decision recorded for this attempt');
  });
  expect(requested).toEqual(['first,second']);
  const next = findButton(target, 'Next');
  expect(next).toBeDefined();
  next?.click();
  await eventually(() => expect(target.textContent).toContain('chosen-third'));
  expect(requested).toEqual(['first,second', 'third']);
});

it('never reports a failed decision lookup as no decision', async () => {
  serve(
    routes({
      'GET /api/v1/code/attempts': { items: [attempt('first'), attempt('second')] },
      'GET /api/v1/code/decisions': problem(503, 'Decision lookup failed')
    })
  );
  const target = render();
  await eventually(() => expect(target.textContent?.match(/Decision lookup failed/g)).toHaveLength(2));
  expect(target.textContent).not.toContain('No decision recorded for this attempt');
});

it('keeps trees on screen but unretirable while the next page loads', async () => {
  const held = Promise.withResolvers<Response>();
  serve(
    routes({
      'GET /api/v1/code/bindings': (request) =>
        new URL(request.url).searchParams.has('cursor')
          ? held.promise
          : json({ items: [binding('first')], next_cursor: 'next' })
    })
  );
  const { target } = mountWithState(CodeDiagnostics, { projectId: 'project', kind: 'bindings', allowed: true });
  await eventually(() => expect(target.textContent).toContain('conversation-first'));
  findButton(target, 'Next')?.click();
  await eventually(() => expect(findButton(target, 'Next')?.disabled).toBe(true));
  expect(target.textContent).toContain('conversation-first');
  expect(findButton(target, 'Retire tree')?.disabled).toBe(true);

  held.resolve(json({ items: [binding('second')] }));
  await eventually(() => expect(target.textContent).toContain('conversation-second'));
  expect(target.textContent).not.toContain('conversation-first');
  expect(findButton(target, 'Retire tree')?.disabled).toBe(false);
});

it('loads account filter choices even when displayed attempts are paid-only', async () => {
  serve(
    routes({
      'GET /api/v1/code/attempts': {
        items: [{ ...attempt('paid-only'), account_id: null, paid_provider_id: 'paid-provider-1' }]
      },
      'GET /api/v1/code/accounts': { items: [{ id: 'acc-1', name: 'Personal Codex' }] }
    })
  );
  const target = render();
  await eventually(() => {
    const account = findControl(target, 'Account', HTMLSelectElement);
    expect([...account.options].map((option) => option.textContent?.trim())).toContain('Personal Codex');
  });
});

it('opens attempts filtered by full binding ID from a binding card', async () => {
  const fullId = '11111111-2222-3333-4444-555555555555';
  const requestedBindings: string[] = [];
  serve(
    routes({
      'GET /api/v1/code/bindings': { items: [binding(fullId)] },
      'GET /api/v1/code/attempts': (request) => {
        requestedBindings.push(new URL(request.url).searchParams.get('binding_id') ?? '');
        return { items: [attempt('att-1')] };
      }
    })
  );
  const { target } = mountWithState(CodeDiagnostics, { projectId: 'project', kind: 'bindings', allowed: false });
  await eventually(() => expect(findButton(target, 'View attempts')).toBeDefined());
  expect(target.querySelector('button[aria-label="Copy binding ID"]')).not.toBeNull();
  findButton(target, 'View attempts')?.click();
  await eventually(() => expect(requestedBindings).toEqual([fullId]));
});

it('exposes full end-user digest copy and filter actions on refusal cards', async () => {
  const fullDigest = 'a'.repeat(64);
  const requestedDigests: (string | null)[] = [];
  serve(
    routes({
      'GET /api/v1/code/refusals': (request) => {
        requestedDigests.push(new URL(request.url).searchParams.get('end_user_digest'));
        return {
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
        };
      }
    })
  );
  const { target } = mountWithState(CodeDiagnostics, { projectId: 'project', kind: 'refusals', allowed: false });
  await eventually(() => expect(target.querySelector('button[aria-label="Copy end-user digest"]')).not.toBeNull());
  findButton(target, 'Filter')?.click();
  await eventually(() => expect(requestedDigests).toContain(fullDigest));
});
