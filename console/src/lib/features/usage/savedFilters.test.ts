import { describe, expect, it } from 'vitest';
import {
  groupSavedViews,
  savedViewDirectUrl,
  savedViewFiltersToSearch,
  searchToSavedViewFilters,
  type SavedView
} from './savedFilters.js';

describe('saved usage and history views', () => {
  it('converts multi-tag usage search params into validated SavedViewFilters and back', () => {
    const search =
      '?start=2026-01-01T00%3A00%3A00Z&end=2026-01-02T00%3A00%3A00Z&dimension=attribution&granularity=day&route=chat&session_id=sess-1&attribution_key=team&attribution=team%3Dcore&attribution=env%3Dprod&attribution_match=any&api_token=secret-should-drop&cursor=next';

    const filters = searchToSavedViewFilters('usage', search);
    expect(filters).toEqual({
      start: '2026-01-01T00:00:00Z',
      end: '2026-01-02T00:00:00Z',
      dimension: 'attribution',
      granularity: 'day',
      route: 'chat',
      session_id: 'sess-1',
      attribution_key: 'team',
      attributions: [
        { key: 'team', value: 'core' },
        { key: 'env', value: 'prod' }
      ],
      attribution_match: 'any'
    });
    expect('api_token' in filters).toBe(false);
    expect('cursor' in filters).toBe(false);

    const roundTripped = savedViewFiltersToSearch('usage', filters);
    const parsed = new URLSearchParams(roundTripped);
    expect(parsed.get('route')).toBe('chat');
    expect(parsed.get('session_id')).toBe('sess-1');
    expect(parsed.getAll('attribution')).toEqual(['team=core', 'env=prod']);
    expect(parsed.get('attribution_match')).toBe('any');
  });

  it('converts history search params including status_code and drops usage-only fields', () => {
    const filters = searchToSavedViewFilters(
      'history',
      '?route=demo&status_code=502&dimension=route&attribution=team%3Dcore&attribution=tier'
    );
    expect(filters).toEqual({
      route: 'demo',
      status_code: 502,
      attributions: [{ key: 'team', value: 'core' }, { key: 'tier' }]
    });
    expect(savedViewDirectUrl('https://olp.example', '/requests', 'history', filters)).toBe(
      'https://olp.example/requests?route=demo&status_code=502&attribution=team%3Dcore&attribution=tier'
    );
  });

  it('keeps payload and guardrail filters when a history view is saved and re-applied', () => {
    const search = '?search=invoice&has_payload=true&guardrail_id=pii&guardrail_outcome=blocked';
    const filters = searchToSavedViewFilters('history', search);
    expect(savedViewFiltersToSearch('history', filters)).toBe(
      '?search=invoice&guardrail_id=pii&guardrail_outcome=blocked&has_payload=true'
    );
  });

  it('retains chart metrics and feedback constraints only for their scope', () => {
    const search = '?metric=latency&has_feedback=true&feedback_min=0&feedback_max=2.5';
    const usage = searchToSavedViewFilters('usage', search);
    const history = searchToSavedViewFilters('history', search);
    expect(usage).toEqual({ metric: 'latency' });
    expect(savedViewFiltersToSearch('usage', usage)).toBe('?metric=latency');
    expect(history).toEqual({ has_feedback: true, feedback_min: 0, feedback_max: 2.5 });
    expect(savedViewFiltersToSearch('history', history)).toBe('?has_feedback=true&feedback_min=0&feedback_max=2.5');
    expect(savedViewFiltersToSearch('history', { has_feedback: false })).toBe('?has_feedback=false');
  });

  it('groups views into Personal and Shared option groups', () => {
    const base = {
      scope: 'usage' as const,
      owner_user_id: '11111111-1111-7111-8111-111111111111',
      filters: {},
      can_edit: true,
      etag: '22222222-2222-7222-8222-222222222222',
      created_at: '2026-01-01T00:00:00Z',
      updated_at: '2026-01-01T00:00:00Z'
    };
    const views: SavedView[] = [
      { ...base, id: '1', name: 'My triage', visibility: 'personal', project_id: null },
      {
        ...base,
        id: '2',
        name: 'FinOps Q1',
        visibility: 'project',
        project_id: '33333333-3333-7333-8333-333333333333'
      },
      { ...base, id: '3', name: 'Global 5xx', visibility: 'installation', project_id: null }
    ];

    expect(groupSavedViews(views)).toEqual([
      { label: 'Personal', options: [{ value: '1', label: 'My triage' }] },
      {
        label: 'Shared',
        options: [
          { value: '2', label: 'FinOps Q1 (Project)' },
          { value: '3', label: 'Global 5xx (Installation)' }
        ]
      }
    ]);
  });
});
