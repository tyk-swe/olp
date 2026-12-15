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
  return mountWithState(CodeDiagnostics, { projectId: 'project', kind: 'attempts', allowed: false }).target;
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

it('keeps the project and supported filters across activity views and conversation drill-down', async () => {
  const requests: URL[] = [];
  const capture = (request: Request) => {
    const url = new URL(request.url);
    requests.push(url);
    return { items: url.pathname.endsWith('/bindings') ? [binding('tree')] : [] };
  };
  serve(
    routes({
      'GET /api/v1/code/routes': { items: [{ id: 'route', slug: 'team' }] },
      'GET /api/v1/code/accounts': { items: [{ id: 'account', name: 'Team account' }] },
      'GET /api/v1/code/attempts': capture,
      'GET /api/v1/code/bindings': capture,
      'GET /api/v1/code/refusals': capture,
      'GET /api/v1/code/token-windows': capture
    })
  );
  const { target } = mountWithState(
    CodeDiagnostics,
    { projectId: 'team-project', initialRoute: 'route', initialAccount: 'account', allowed: false },
    { attach: true }
  );
  const lastRequest = () => Object.fromEntries(requests.at(-1)!.searchParams);
  const scope = { project_id: 'team-project', route_id: 'route', account_id: 'account' };
  await eventually(() => {
    expect(findControl(target, 'Route', HTMLSelectElement).value).toBe('route');
    expect(findControl(target, 'Account', HTMLSelectElement).value).toBe('account');
    expect(lastRequest()).toMatchObject(scope);
  });
  findControl(target, 'Refusals').click();
  await eventually(() => expect(requests.at(-1)?.pathname).toBe('/api/v1/code/refusals'));
  expect(lastRequest()).toMatchObject({ project_id: 'team-project', route_id: 'route' });
  expect(lastRequest()).not.toHaveProperty('account_id');
  findControl(target, 'Token windows').click();
  await eventually(() => expect(requests.at(-1)?.pathname).toBe('/api/v1/code/token-windows'));
  expect(lastRequest()).not.toHaveProperty('route_id');
  expect(lastRequest()).not.toHaveProperty('account_id');
  findControl(target, 'Conversation trees').click();
  await eventually(() => expect(findButton(target, 'View attempts')).toBeDefined());
  expect(lastRequest()).toMatchObject(scope);
  findButton(target, 'View attempts')?.click();
  await eventually(() => expect(lastRequest()).toMatchObject({ ...scope, binding_id: 'tree' }));
  findButton(target, 'Clear')?.click();
  await eventually(() => expect(lastRequest()).not.toHaveProperty('binding_id'));
  expect(lastRequest()).not.toHaveProperty('route_id');
  expect(lastRequest()).not.toHaveProperty('account_id');
  expect(lastRequest().project_id).toBe('team-project');
});

it('explains an upstream refusal even when usage settled', async () => {
  serve(
    routes({
      'GET /api/v1/code/attempts': {
        items: [{ ...attempt('limited'), outcome: 'rejected', outcome_origin: 'upstream', upstream_status: 429 }]
      },
      'GET /api/v1/code/decisions': { items: [] }
    })
  );
  const target = render();
  await eventually(() => expect(target.textContent).toContain('Rejected'));
  expect(target.textContent).toContain('Usage · Settled');
  expect(target.textContent).toContain('HTTP 429');
  expect(target.textContent).toContain('remaining allowance');
});
