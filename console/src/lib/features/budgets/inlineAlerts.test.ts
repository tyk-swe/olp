import { describe, expect, it, vi } from 'vitest';
import { notificationQueries, type Destination, type Rule } from '#lib/features/notifications/api.js';
import {
  InlineAlertSyncError,
  availableDestinations,
  formatAlertSyncFailure,
  inlineAlertRows,
  inlineAlertsChanged,
  matchingThresholdRules,
  saveInlineAlertsAndInvalidate,
  syncInlineAlerts,
  validateInlineAlerts
} from './inlineAlerts';

const makeRule = (overrides: Partial<Rule> = {}): Rule =>
  ({
    id: 'rule-1',
    name: 'Project monthly 80% alert',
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

describe('inlineAlerts helpers', () => {
  it('filters matching budget.threshold rules by subject kind and id', () => {
    const rules = [
      makeRule({ id: 'match', subject_kind: 'project', subject_id: 'proj-1' }),
      makeRule({ id: 'other-kind', subject_kind: 'organization', subject_id: 'proj-1' }),
      makeRule({ id: 'other-id', subject_kind: 'project', subject_id: 'proj-2' }),
      makeRule({ id: 'other-event', event: 'budget.exhausted' })
    ];
    expect(matchingThresholdRules(rules, 'project', 'proj-1').map((r) => r.id)).toEqual(['match']);
  });

  it('filters destinations by project scope', () => {
    const destinations = [
      makeDest({ id: 'inst', project_id: null }),
      makeDest({ id: 'p1', project_id: 'proj-1' }),
      makeDest({ id: 'p2', project_id: 'proj-2' })
    ];
    expect(availableDestinations(destinations, null).map((d) => d.id)).toEqual(['inst']);
    expect(availableDestinations(destinations, 'proj-1').map((d) => d.id)).toEqual(['p1']);
  });

  it('validates threshold bounds, required destination, and duplicate rows', () => {
    expect(
      validateInlineAlerts([
        { key: '1', window_kind: 'month', threshold_percent: '80', destination_id: 'dest-1' },
        { key: '2', window_kind: 'month', threshold_percent: '100', destination_id: 'dest-1' }
      ])
    ).toEqual({ ok: true });

    const invalid = validateInlineAlerts([
      { key: 'bad-pct', window_kind: 'day', threshold_percent: '0', destination_id: 'dest-1' },
      { key: 'no-dest', window_kind: 'week', threshold_percent: '50', destination_id: '' }
    ]);
    expect(invalid.ok).toBe(false);
    if (!invalid.ok) {
      expect(invalid.rowErrors['bad-pct']?.threshold_percent).toContain('1 to 100');
      expect(invalid.rowErrors['no-dest']?.destination_id).toContain('destination');
    }

    const dup = validateInlineAlerts([
      { key: 'a', window_kind: 'month', threshold_percent: '80', destination_id: 'dest-1' },
      { key: 'b', window_kind: 'month', threshold_percent: '80', destination_id: 'dest-1' }
    ]);
    expect(dup.ok).toBe(false);
    if (!dup.ok) {
      expect(dup.rowErrors['b']?.duplicate).toContain('Duplicate');
    }
  });

  it('detects changes and syncs deletions, updates, and creations in order', async () => {
    const kept = makeRule({ id: 'r-keep', window_kind: 'month', threshold_percent: 80, destination_id: 'dest-1' });
    const edited = makeRule({ id: 'r-edit', window_kind: 'day', threshold_percent: 50, destination_id: 'dest-1' });
    const removed = makeRule({ id: 'r-del', window_kind: 'week', threshold_percent: 90, destination_id: 'dest-1' });
    const initialRules = [kept, edited, removed];

    const unchanged = inlineAlertRows(initialRules);
    expect(inlineAlertsChanged(initialRules, unchanged)).toBe(false);

    const nextRows = [
      unchanged[0],
      { ...unchanged[1], threshold_percent: '75', destination_id: 'dest-2' },
      { key: 'new-1', window_kind: 'month' as const, threshold_percent: '100', destination_id: 'dest-2' }
    ];
    expect(inlineAlertsChanged(initialRules, nextRows)).toBe(true);

    const calls: string[] = [];
    const create = vi.fn(async (input) => {
      calls.push(`create:${input.window_kind}:${input.threshold_percent}:${input.destination_id}`);
      return makeRule({ id: 'r-new' });
    });
    const update = vi.fn(async (rule, input) => {
      calls.push(`update:${rule.id}:${input.threshold_percent}:${input.destination_id}`);
      return rule;
    });
    const remove = vi.fn(async (rule) => {
      calls.push(`delete:${rule.id}`);
    });

    const result = await syncInlineAlerts({
      initialRules,
      rows: nextRows,
      subjectKind: 'project',
      subjectId: 'proj-1',
      projectId: 'proj-1',
      subjectLabel: 'Project budget',
      create,
      update,
      remove,
      newRequestId: () => 'req-id'
    });

    expect(calls).toEqual(['delete:r-del', 'update:r-edit:75:dest-2', 'create:month:100:dest-2']);
    expect(result.ok).toBe(true);
    expect(result.deletedIds).toEqual(['r-del']);
    expect(result.updated.map((item) => item.rule.id)).toEqual(['r-edit']);
    expect(result.created.map((item) => item.rule.id)).toEqual(['r-new']);
    expect(result.failures).toEqual([]);
    expect(result.rowErrors).toEqual({});
    expect(result.reconciledRows[2]).toMatchObject({ key: 'r-new', ruleId: 'r-new' });
  });

  it('reconciles committed mutations and reports per-row errors on partial failure', async () => {
    const edited = makeRule({ id: 'r-edit', window_kind: 'day', threshold_percent: 50, destination_id: 'dest-1' });
    const removed = makeRule({ id: 'r-del', window_kind: 'week', threshold_percent: 90, destination_id: 'dest-1' });
    const initialRules = [edited, removed];

    const nextRows = [
      { ...inlineAlertRows([edited])[0], threshold_percent: '60' },
      { key: 'new-ok', window_kind: 'month' as const, threshold_percent: '80', destination_id: 'dest-1' },
      { key: 'new-fail', window_kind: 'month' as const, threshold_percent: '95', destination_id: 'dest-2' }
    ];

    const calls: string[] = [];
    const remove = vi.fn(async (rule) => {
      calls.push(`delete:${rule.id}`);
    });
    const update = vi.fn(async (rule, input) => {
      calls.push(`update:${rule.id}:${input.threshold_percent}`);
      return makeRule({ ...rule, threshold_percent: input.threshold_percent, etag: 'etag-2' });
    });
    const create = vi.fn(async (input) => {
      calls.push(`create:${input.threshold_percent}`);
      if (input.threshold_percent === 95) {
        throw new Error('Destination dest-2 is disabled.');
      }
      return makeRule({ id: 'r-created', name: input.name, threshold_percent: input.threshold_percent });
    });

    const result = await syncInlineAlerts({
      initialRules,
      rows: nextRows,
      subjectKind: 'project',
      subjectId: 'proj-1',
      projectId: 'proj-1',
      subjectLabel: 'Project budget',
      create,
      update,
      remove,
      newRequestId: () => 'req-id'
    });

    expect(calls).toEqual(['delete:r-del', 'update:r-edit:60', 'create:80', 'create:95']);
    expect(result.ok).toBe(false);
    expect(result.deletedIds).toEqual(['r-del']);
    expect(result.updated).toHaveLength(1);
    expect(result.created).toHaveLength(1);
    expect(result.failures).toHaveLength(1);
    expect(result.failures[0]).toMatchObject({
      action: 'create',
      key: 'new-fail',
      message: 'Destination dest-2 is disabled.'
    });
    expect(result.rowErrors).toEqual({ 'new-fail': { save: 'Destination dest-2 is disabled.' } });
    expect(result.reconciledRows).toEqual([
      expect.objectContaining({ key: 'r-edit', ruleId: 'r-edit', threshold_percent: '60' }),
      expect.objectContaining({ key: 'r-created', ruleId: 'r-created', threshold_percent: '80' }),
      expect.objectContaining({ key: 'new-fail', threshold_percent: '95' })
    ]);
    expect(result.reconciledRows[2].ruleId).toBeUndefined();
    expect(formatAlertSyncFailure(result, { budgetSaved: true, subjectLabel: 'Project budget' })).toBe(
      'Project budget saved and 3 alert changes saved, but 1 alert failed to save: Destination dest-2 is disabled.'
    );
  });

  it('saveInlineAlertsAndInvalidate succeeds without running onError or invalidating queries', async () => {
    const reconcile = vi.fn();
    const onError = vi.fn();
    const invalidateQueries = vi.fn(async () => {});
    const create = vi.fn(async () => makeRule({ id: 'r-new' }));

    await saveInlineAlertsAndInvalidate(
      {
        initialRules: [],
        rows: [{ key: 'new-1', window_kind: 'month', threshold_percent: '80', destination_id: 'dest-1' }],
        reconcile
      },
      {
        subjectKind: 'api_key',
        subjectId: 'key-1',
        projectId: 'proj-1',
        subjectLabel: 'Prod key',
        create,
        update: vi.fn(),
        remove: vi.fn(),
        newRequestId: () => 'req-id'
      },
      { queryClient: { invalidateQueries }, invalidateKeys: [['api-keys'], ['overview']], onError }
    );

    expect(create).toHaveBeenCalledTimes(1);
    expect(reconcile).not.toHaveBeenCalled();
    expect(onError).not.toHaveBeenCalled();
    expect(invalidateQueries).not.toHaveBeenCalled();
  });

  it('saveInlineAlertsAndInvalidate reconciles, runs onError before invalidating supplied keys plus notifications, and rethrows InlineAlertSyncError', async () => {
    const events: string[] = [];
    const reconcile = vi.fn(() => {
      events.push('reconcile');
    });
    const onError = vi.fn(() => {
      events.push('onError');
    });
    const invalidateQueries = vi.fn(async (filters?: { queryKey?: readonly unknown[] }) => {
      const label = Array.isArray(filters?.queryKey) ? filters.queryKey.join(':') : 'unknown';
      events.push(`invalidate:${label}`);
      if (label === 'budget-groups') {
        throw new Error('cache refresh failed');
      }
    });

    await expect(
      saveInlineAlertsAndInvalidate(
        {
          initialRules: [],
          rows: [{ key: 'new-1', window_kind: 'month', threshold_percent: '80', destination_id: 'dest-1' }],
          reconcile
        },
        {
          subjectKind: 'budget_group',
          subjectId: 'bg-1',
          projectId: 'proj-1',
          subjectLabel: 'Team budget',
          create: vi.fn(async () => {
            throw new Error('Destination disabled');
          }),
          update: vi.fn(),
          remove: vi.fn(),
          newRequestId: () => 'req-id'
        },
        { queryClient: { invalidateQueries }, invalidateKeys: [['budget-groups']], onError }
      )
    ).rejects.toSatisfy(
      (err: unknown) =>
        err instanceof InlineAlertSyncError && err.message === 'Alert could not be saved: Destination disabled'
    );

    expect(events).toEqual([
      'reconcile',
      'onError',
      'invalidate:budget-groups',
      `invalidate:${notificationQueries.root.join(':')}`
    ]);
    expect(reconcile).toHaveBeenCalledTimes(1);
    expect(onError).toHaveBeenCalledTimes(1);
    expect(invalidateQueries).toHaveBeenCalledTimes(2);
  });
});
