import { expect, it } from 'vitest';
import { flushSync } from 'svelte';
import { FIELDS } from '#lib/copy/glossary.js';
import { problem, routes, serve } from '#lib/session/test/transport.js';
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
  const copyBindingId = findButton(target, 'Copy for binding ID');
  expect(copyBindingId).toBeDefined();
  expect(copyBindingId!.getAttribute('aria-label')).toBeNull();
  findButton(target, 'View attempts')?.click();
  await eventually(() => expect(requestedBindings).toEqual([fullId]));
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

it('shows plain-language glossary guidance for ID lookup filters', async () => {
  serve(routes({ 'GET /api/v1/code/attempts': { items: [] }, 'GET /api/v1/code/decisions': { items: [] } }));
  const target = render();
  const details = await eventually(() => {
    const found = target.querySelector<HTMLDetailsElement>('details');
    expect(found).not.toBeNull();
    return found!;
  });

  details.open = true;
  details.dispatchEvent(new Event('toggle'));
  flushSync();

  const attemptInput = findControl(target, FIELDS.attemptId.label, HTMLInputElement);
  const bindingInput = findControl(target, FIELDS.bindingId.label, HTMLInputElement);
  const endUserInput = findControl(target, FIELDS.endUserHash.label, HTMLInputElement);

  expect(attemptInput.placeholder).toBe(FIELDS.attemptId.placeholder);
  expect(bindingInput.placeholder).toBe(FIELDS.bindingId.placeholder);
  expect(endUserInput.placeholder).toBe(FIELDS.endUserHash.placeholder);
  expect(target.textContent).toContain(FIELDS.attemptId.hint);
  expect(target.textContent).toContain(FIELDS.bindingId.hint);
  expect(target.textContent).toContain(FIELDS.endUserHash.hint);
});
