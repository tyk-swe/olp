import { expect, it } from 'vitest';
import { routes, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { clickButton, findControl, mountWithState, setFieldValue } from '#test/mount.js';
import ProjectEndUsersPanel from './ProjectEndUsersPanel.svelte';

const projectId = '00000000-0000-4000-8000-000000000010';
const digestA = 'a'.repeat(64);
const digestB = 'b'.repeat(64);

function makeEntry(
  digest: string,
  opts: { tier?: string | null; blocked?: boolean; monthly?: string; etag?: string } = {}
) {
  return {
    end_user_digest: digest,
    limit_template: opts.tier ?? null,
    limits: {},
    effective_limits: opts.monthly ? { monthly_cost_limit: opts.monthly } : {},
    blocked: opts.blocked ?? false,
    etag: opts.etag ?? '00000000-0000-4000-8000-000000000099',
    created_at: '2026-01-01T00:00:00Z',
    updated_at: '2026-01-01T00:00:00Z'
  };
}

it('adds an end user by raw ID with a tier, searches, and toggles block status', async () => {
  const entries = [makeEntry(digestA, { tier: 'pro', monthly: '250.00', blocked: false })];
  const postedBodies: Record<string, unknown>[] = [];
  const putBodies: Record<string, unknown>[] = [];
  const queries: string[] = [];

  serve(
    routes({
      [`GET /api/v1/projects/${projectId}/limit-templates`]: {
        templates: { free: { monthly_cost_limit: '10.00' }, pro: { monthly_cost_limit: '250.00' } },
        etag: 'tmpl-etag'
      },
      [`GET /api/v1/projects/${projectId}/end-users`]: (request) => {
        const url = new URL(request.url);
        queries.push(url.search);
        const q = url.searchParams.get('q');
        if (q === 'cust_raw_42') {
          return { items: entries.filter((item) => item.end_user_digest === digestB), next_cursor: null };
        }
        return { items: [...entries], next_cursor: null };
      },
      [`POST /api/v1/projects/${projectId}/end-users`]: async (request) => {
        const body = (await request.json()) as Record<string, unknown>;
        postedBodies.push(body);
        const created = makeEntry(digestB, {
          tier: (body.limit_template as string | null) ?? null,
          blocked: Boolean(body.blocked),
          monthly: '250.00',
          etag: '00000000-0000-4000-8000-000000000100'
        });
        entries.push(created);
        return created;
      },
      [`PUT /api/v1/projects/${projectId}/end-users/${digestA}`]: async (request) => {
        const body = (await request.json()) as Record<string, unknown>;
        putBodies.push(body);
        entries[0] = { ...entries[0], blocked: Boolean(body.blocked), etag: '00000000-0000-4000-8000-000000000101' };
        return entries[0];
      }
    }),
    ['read', 'keys']
  );

  const { target } = mountWithState(ProjectEndUsersPanel, { projectId, editable: true }, { attach: true });

  await eventually(() => expect(target.querySelector('tbody')?.textContent).toContain('pro'));
  expect(target.querySelector('tbody')?.textContent).toContain('$250.00/mo');

  // Toggle block on the first entry.
  clickButton(target, 'Block');
  await eventually(() => expect(putBodies).toHaveLength(1));
  expect(putBodies[0]).toMatchObject({ blocked: true, limit_template: 'pro' });
  await eventually(() => expect(target.querySelector('tbody')?.textContent).toContain('Blocked'));

  // Add a new end user by raw ID.
  clickButton(target, 'Add end user');
  await eventually(() => expect(findControl(target, 'End-user ID or SHA-256 hash')).toBeTruthy());
  setFieldValue(findControl(target, 'End-user ID or SHA-256 hash')!, 'cust_raw_42');
  clickButton(target, 'Save');

  await eventually(() => expect(postedBodies).toHaveLength(1));
  expect(postedBodies[0]).toMatchObject({ end_user_id: 'cust_raw_42', blocked: false });
  expect(postedBodies[0]).not.toHaveProperty('end_user_digest');

  // Search by raw ID sends ?q=cust_raw_42 to the server.
  setFieldValue(findControl(target, 'Find end user')!, 'cust_raw_42');
  clickButton(target, 'Search');
  await eventually(() => expect(queries.some((q) => q.includes('q=cust_raw_42'))).toBe(true));
});

it('edits a lifetime limit into a recurring throttled budget with rollover', async () => {
  const entry = {
    ...makeEntry(digestA),
    limits: { total_cost_limit: '250' },
    effective_limits: { total_cost_limit: '250' }
  };
  const writes: Record<string, unknown>[] = [];
  serve(
    routes({
      [`GET /api/v1/projects/${projectId}/limit-templates`]: { templates: {} },
      [`GET /api/v1/projects/${projectId}/end-users`]: { items: [entry], next_cursor: null },
      [`PUT /api/v1/projects/${projectId}/end-users/${digestA}`]: async (request) => {
        writes.push((await request.json()) as Record<string, unknown>);
        return entry;
      }
    }),
    ['read', 'keys']
  );
  const { target } = mountWithState(ProjectEndUsersPanel, { projectId, editable: true }, { attach: true });
  await eventually(() => expect(target.querySelector('tbody')?.textContent).toContain('$250/lifetime'));
  clickButton(target, 'Edit');
  const open = async (label: string) => {
    const summary = await eventually(() => {
      const node = [...target.querySelectorAll('summary')].find((el) => el.textContent?.includes(label));
      expect(node).toBeDefined();
      return node!;
    });
    summary.click();
  };
  await open('Custom limit overrides');
  const mode = await eventually(() => findControl(target, 'Enforcement mode', HTMLSelectElement));
  expect(mode.value).toBe('');
  setFieldValue(mode, 'throttle', 'change');
  setFieldValue(findControl(target, 'Rate after exhaustion (%)'), '25');
  setFieldValue(findControl(target, 'Fallback requests per minute'), '8');
  await open('Budget rollover');
  const cap = await eventually(() => findControl(target, 'Unused balance carryover cap'));
  setFieldValue(cap, '12.5');
  clickButton(target, 'Save');
  await eventually(() => expect(target.textContent).toContain('Rollover requires a daily'));
  expect(writes).toHaveLength(0);
  await eventually(() => expect(document.activeElement).toBe(cap));
  setFieldValue(findControl(target, 'Budget duration'), '1h');
  expect(cap.closest('details')?.open).toBe(true);
  clickButton(target, 'Save');
  await eventually(() => expect(writes).toHaveLength(1));
  expect(writes[0]).toMatchObject({
    limits: {
      total_cost_limit: '250',
      budget_duration: '1h',
      enforcement_mode: 'throttle',
      throttle_percent: 25,
      throttle_requests_per_minute: 8,
      rollover_unused_cap: '12.5'
    }
  });
});
