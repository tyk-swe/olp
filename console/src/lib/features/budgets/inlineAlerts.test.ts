import { describe, expect, it, vi } from 'vitest';
import type { Destination, Rule } from '#lib/features/notifications/api.js';
import {
  availableDestinations,
  inlineAlertRows,
  inlineAlertsChanged,
  matchingThresholdRules,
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

    await syncInlineAlerts({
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
  });
});
