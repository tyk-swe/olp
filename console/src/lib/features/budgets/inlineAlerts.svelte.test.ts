import { flushSync } from 'svelte';
import { describe, expect, it } from 'vitest';
import type { Destination, Rule } from '#lib/features/notifications/api.js';
import { json, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { mountState } from '#test/mount.js';
import type { BudgetSubjectKind, SyncInlineAlertsResult } from './inlineAlerts.js';
import { useInlineAlerts } from './inlineAlerts.svelte.js';

const makeRule = (overrides: Partial<Rule> = {}): Rule =>
  ({
    id: 'rule-1',
    name: 'Monthly 80% alert',
    event: 'budget.threshold',
    project_id: 'proj-1',
    subject_kind: 'project',
    subject_id: 'proj-1',
    window_kind: 'month',
    threshold_percent: 80,
    destination_id: 'dest-1',
    destination_name: 'Slack #finops',
    enabled: true,
    etag: 'etag-1',
    ...overrides
  }) as Rule;

const makeDest = (overrides: Partial<Destination> = {}): Destination =>
  ({
    id: 'dest-1',
    name: 'Slack #finops',
    type: 'slack',
    project_id: 'proj-1',
    etag: 'dest-etag-1',
    ...overrides
  }) as Destination;

describe('useInlineAlerts', () => {
  it('syncs rules on async subject load and subject switches without clobbering dirty edits', async () => {
    let rules: Rule[] = [
      makeRule({ id: 'r-1', subject_id: 'proj-1', threshold_percent: 80, etag: 'e1' }),
      makeRule({ id: 'r-2', subject_id: 'proj-2', threshold_percent: 90, etag: 'e2' })
    ];
    let rulesFetches = 0;

    serve(
      (request) => {
        const path = new URL(request.url).pathname;
        if (path === '/api/v1/notifications/rules') {
          rulesFetches += 1;
          return json({ items: rules });
        }
        if (path === '/api/v1/notifications/destinations') {
          return json({ items: [makeDest({ id: 'dest-1', project_id: 'proj-1' })] });
        }
        return json({ items: [] });
      },
      ['read', 'configure', 'settings']
    );

    const { value, client } = mountState(() => {
      let subjectId = $state('');
      const alerts = useInlineAlerts({
        subjectKind: () => 'project',
        subjectId: () => subjectId,
        projectId: () => subjectId || null,
        canManage: () => true,
        requireSubjectId: () => true
      });
      return {
        alerts,
        setSubjectId: (next: string) => {
          subjectId = next;
          flushSync();
        }
      };
    });

    // Queries stay idle until subjectId resolves when requireSubjectId is true.
    expect(rulesFetches).toBe(0);
    expect(value.alerts.rows).toEqual([]);

    // Async subjectId load syncs matching rules.
    value.setSubjectId('proj-1');
    await eventually(() => expect(value.alerts.rows).toHaveLength(1));
    expect(value.alerts.rows[0]).toMatchObject({ ruleId: 'r-1', threshold_percent: '80' });
    expect(value.alerts.dirty).toBe(false);

    // Dirty edit is preserved across a background refetch for the same subject.
    value.alerts.rows[0].threshold_percent = '65';
    flushSync();
    expect(value.alerts.dirty).toBe(true);

    rules = [
      makeRule({ id: 'r-1', subject_id: 'proj-1', threshold_percent: 85, etag: 'e1-v2' }),
      makeRule({ id: 'r-2', subject_id: 'proj-2', threshold_percent: 90, etag: 'e2' })
    ];
    await client.invalidateQueries({ queryKey: ['notifications', 'rules'] });
    await eventually(() => expect(rulesFetches).toBeGreaterThanOrEqual(2));
    expect(value.alerts.rows[0].threshold_percent).toBe('65');

    // Switching subjects resets rows and clears any stale errors.
    value.alerts.rows[0].threshold_percent = '0';
    expect(value.alerts.validate()).toBe(false);
    expect(value.alerts.error).not.toBe('');

    value.setSubjectId('proj-2');
    await eventually(() => expect(value.alerts.rows[0]?.ruleId).toBe('r-2'));
    expect(value.alerts.rows).toHaveLength(1);
    expect(value.alerts.rows[0].threshold_percent).toBe('90');
    expect(value.alerts.rowErrors).toEqual({});
    expect(value.alerts.error).toBe('');
  });

  it('preserves unsaved alert rows when transitioning from create mode to edit mode after partial failure', async () => {
    serve(
      (request) => {
        const path = new URL(request.url).pathname;
        if (path === '/api/v1/notifications/rules') return json({ items: [] });
        if (path === '/api/v1/notifications/destinations') {
          return json({ items: [makeDest({ id: 'dest-1', project_id: 'proj-1' })] });
        }
        return json({ items: [] });
      },
      ['read', 'configure', 'settings']
    );

    const { value } = mountState(() => {
      let subjectId = $state('');
      let isCreate = $state(true);
      const alerts = useInlineAlerts({
        subjectKind: () => 'budget_group',
        subjectId: () => subjectId,
        projectId: () => 'proj-1',
        canManage: () => true,
        isCreate: () => isCreate
      });
      return {
        alerts,
        transitionToEdit: (id: string) => {
          subjectId = id;
          isCreate = false;
          flushSync();
        }
      };
    });

    await eventually(() => expect(value.alerts.scopedDestinations).toHaveLength(1));
    value.alerts.rows = [{ key: 'new-1', window_kind: 'month', threshold_percent: '80', destination_id: 'dest-1' }];
    flushSync();

    value.transitionToEdit('group-created');
    await eventually(() => expect(value.alerts.loading).toBe(false));
    expect(value.alerts.rows).toHaveLength(1);
    expect(value.alerts.rows[0].key).toBe('new-1');
  });

  it('prunes invalid create-mode alert destinations when project scope changes', async () => {
    serve(
      (request) => {
        const path = new URL(request.url).pathname;
        if (path === '/api/v1/notifications/destinations') {
          return json({
            items: [
              makeDest({ id: 'dest-a1', name: 'A1', project_id: 'proj-a' }),
              makeDest({ id: 'dest-b1', name: 'B1', project_id: 'proj-b' })
            ]
          });
        }
        return json({ items: [] });
      },
      ['read', 'configure', 'settings']
    );

    const { value } = mountState(() => {
      let projectId = $state<string | null>('proj-a');
      const alerts = useInlineAlerts({
        subjectKind: () => 'api_key',
        subjectId: () => '',
        projectId: () => projectId,
        canManage: () => true,
        isCreate: () => true
      });
      return {
        alerts,
        setProjectId: (next: string | null) => {
          projectId = next;
          flushSync();
        }
      };
    });

    await eventually(() => expect(value.alerts.scopedDestinations.map((d) => d.id)).toEqual(['dest-a1']));
    value.alerts.rows = [{ key: 'new-1', window_kind: 'month', threshold_percent: '80', destination_id: 'dest-a1' }];
    flushSync();

    // Switching to proj-b falls back to the first valid destination in proj-b.
    value.setProjectId('proj-b');
    await eventually(() => expect(value.alerts.rows[0].destination_id).toBe('dest-b1'));

    // Switching to a project with no destinations resets destination_id to ''.
    value.setProjectId('proj-empty');
    await eventually(() => expect(value.alerts.rows[0].destination_id).toBe(''));
  });

  it('retries only errored queries when one fails, and refetches both when neither reports an error', async () => {
    let failRules = true;
    let rulesCalls = 0;
    let destCalls = 0;

    serve(
      (request) => {
        const path = new URL(request.url).pathname;
        if (path === '/api/v1/notifications/rules') {
          rulesCalls += 1;
          if (failRules) {
            return json({ title: 'Rules offline', status: 500, detail: 'Rules backend down.' }, 500);
          }
          return json({ items: [makeRule({ id: 'r-1', subject_id: 'proj-1' })] });
        }
        if (path === '/api/v1/notifications/destinations') {
          destCalls += 1;
          return json({ items: [makeDest({ id: 'dest-1', project_id: 'proj-1' })] });
        }
        return json({ items: [] });
      },
      ['read', 'configure', 'settings']
    );

    const { value: alerts } = mountState(() =>
      useInlineAlerts({
        subjectKind: () => 'project',
        subjectId: () => 'proj-1',
        projectId: () => 'proj-1',
        canManage: () => true
      })
    );

    await eventually(() => expect(alerts.unavailable).toBe(true));
    expect(alerts.loadError).toBeTruthy();
    const destCallsBeforeErrorRetry = destCalls;

    // Retry while only rulesQuery is in error: only rulesQuery refetches.
    failRules = false;
    await alerts.retry();
    await eventually(() => expect(alerts.unavailable).toBe(false));
    expect(rulesCalls).toBe(2);
    expect(destCalls).toBe(destCallsBeforeErrorRetry);

    // Retry when neither query reports an error: both refetch.
    await alerts.retry();
    expect(rulesCalls).toBe(3);
    expect(destCalls).toBe(destCallsBeforeErrorRetry + 1);
  });

  it('tracks dirty state, validates rows, builds plans, reconciles failures, marks saved, and reloads', async () => {
    let serverRules: Rule[] = [makeRule({ id: 'r-1', subject_id: 'proj-1', threshold_percent: 80, etag: 'e1' })];

    serve(
      (request) => {
        const path = new URL(request.url).pathname;
        if (path === '/api/v1/notifications/rules') return json({ items: serverRules });
        if (path === '/api/v1/notifications/destinations') {
          return json({ items: [makeDest({ id: 'dest-1', project_id: 'proj-1' })] });
        }
        return json({ items: [] });
      },
      ['read', 'configure', 'settings']
    );

    const { value: alerts, client } = mountState(() =>
      useInlineAlerts({
        subjectKind: () => 'project',
        subjectId: () => 'proj-1',
        projectId: () => 'proj-1',
        canManage: () => true
      })
    );

    await eventually(() => expect(alerts.rows).toHaveLength(1));
    expect(alerts.dirty).toBe(false);
    expect(alerts.buildPlan()).toBeNull();

    // Invalid threshold fails validation and sets rowErrors + error.
    alerts.rows[0].threshold_percent = '150';
    flushSync();
    expect(alerts.dirty).toBe(true);
    expect(alerts.validate()).toBe(false);
    expect(alerts.rowErrors['r-1']?.threshold_percent).toContain('1 to 100');
    expect(alerts.error).toContain('1 to 100');

    alerts.clearErrors();
    expect(alerts.rowErrors).toEqual({});
    expect(alerts.error).toBe('');

    // Valid edit builds a plan and supports partial-failure reconciliation.
    alerts.rows[0].threshold_percent = '90';
    flushSync();
    expect(alerts.validate()).toBe(true);
    const plan = alerts.buildPlan();
    expect(plan).not.toBeNull();
    expect(plan?.rows[0].threshold_percent).toBe('90');

    const partialResult: SyncInlineAlertsResult = {
      ok: false,
      deletedIds: [],
      updated: [],
      created: [],
      failures: [
        { action: 'update', key: 'r-1', ruleId: 'r-1', message: 'Webhook rejected', cause: new Error('fail') }
      ],
      rowErrors: { 'r-1': { save: 'Webhook rejected' } },
      reconciledRows: [{ ...alerts.rows[0] }]
    };
    alerts.reconcile(partialResult, 'Alert could not be saved: Webhook rejected');
    expect(alerts.rowErrors['r-1']?.save).toBe('Webhook rejected');
    expect(alerts.error).toBe('Alert could not be saved: Webhook rejected');

    // markSaved() clears dirty immediately before rulesQuery refetches, then syncs on refresh.
    alerts.clearErrors();
    alerts.markSaved();
    flushSync();
    expect(alerts.dirty).toBe(false);

    serverRules = [makeRule({ id: 'r-1', subject_id: 'proj-1', threshold_percent: 90, etag: 'e2' })];
    await client.invalidateQueries({ queryKey: ['notifications', 'rules'] });
    await eventually(() => expect(alerts.matchedRules[0]?.etag).toBe('e2'));
    expect(alerts.dirty).toBe(false);

    // reload() resets local edits back to server state.
    alerts.rows[0].threshold_percent = '55';
    flushSync();
    expect(alerts.dirty).toBe(true);
    await alerts.reload();
    expect(alerts.rows[0].threshold_percent).toBe('90');
    expect(alerts.dirty).toBe(false);
  });

  it('derives read/edit permissions by project vs installation scope', () => {
    serve(() => json({ items: [] }), ['read', 'keys']);

    const { value } = mountState(() => {
      let projectId = $state<string | null>('proj-1');
      let subjectKind = $state<BudgetSubjectKind>('project');
      const alerts = useInlineAlerts({
        subjectKind: () => subjectKind,
        subjectId: () => 'sub-1',
        projectId: () => projectId,
        canManage: () => true
      });
      return {
        alerts,
        setScope: (nextKind: BudgetSubjectKind, nextProjectId: string | null) => {
          subjectKind = nextKind;
          projectId = nextProjectId;
          flushSync();
        }
      };
    });

    expect(value.alerts.canRead).toBe(true);
    expect(value.alerts.canEdit).toBe(true);

    // Without 'settings', installation-wide rules are read-only.
    value.setScope('installation', null);
    expect(value.alerts.canRead).toBe(true);
    expect(value.alerts.canEdit).toBe(false);
  });
});
