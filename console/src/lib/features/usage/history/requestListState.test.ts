import { describe, expect, it } from 'vitest';
import {
  apiRequestFilters,
  parseRequestsReturnLink,
  requestFilters,
  requestProblem,
  requestSearch,
  requestUrl,
  sessionDrilldownSearch,
  sessionsReturnSearch,
  traceWaterfallSearch,
  type RequestForm
} from './requestListState';

const id = '123e4567-e89b-12d3-a456-426614174000';
const blank = requestUrl.state(new URLSearchParams());

describe('request history filters', () => {
  it('starts on the first page with no applied filters', () => {
    expect(blank.cursor).toBeUndefined();
    expect(blank.history).toEqual([]);
    expect(requestSearch(blank.applied)).toBe('');
  });

  it('round trips a shared link with filters and precise timestamps', () => {
    const source = new URLSearchParams({
      route: ' route-a ',
      provider_id: id,
      model: ' model-a ',
      api_key_id: id,
      project_id: id,
      session_id: 'session-a',
      attribution_key: 'session',
      attribution_value: 'session-a',
      operation: 'embeddings',
      status_code: '0',
      error_class: 'timeout',
      started_after: '2025-04-01T08:00:05.123456789-04:00',
      started_before: '2025-04-02T08:00:07.987654321-04:00'
    });
    const state = requestUrl.state(source);

    expect(state.applied).toMatchObject({
      route: 'route-a',
      provider_id: id,
      model: 'model-a',
      api_key_id: id,
      project_id: id,
      session_id: 'session-a',
      attribution_key: 'session',
      attribution_value: 'session-a',
      operation: 'embeddings',
      status_code: 0,
      error_class: 'timeout',
      started_after: '2025-04-01T08:00:05.123456789-04:00',
      started_before: '2025-04-02T08:00:07.987654321-04:00'
    });
    expect(requestFilters(state, state.applied)).toEqual(state.applied);
    expect(requestProblem(state, false, state.applied)).toBeNull();
    expect(requestUrl.state(new URLSearchParams(requestSearch(state.applied))).applied).toEqual(state.applied);
    expect(requestUrl.search(source)).toBe(requestSearch(state.applied));
  });

  it('retains invalid shared-link input for correction', () => {
    const source = new URLSearchParams({ started_after: 'not-a-time' });
    const state = requestUrl.state(source);

    expect(state.startedAfter).toBe('not-a-time');
    expect(requestProblem(state, true)).toContain('Started after');
    expect(requestUrl.search(source)).toBeNull();
  });

  it.each([
    [{ attributionValue: 'billing' }, 'An attribution value needs its attribution key.'],
    [
      { sessionId: 'one', attributionKey: 'session', attributionValue: 'two' },
      'The session filter conflicts with the attribution value.'
    ],
    [{ operation: 'unknown' }, 'Unknown operation: unknown'],
    [{ statusCode: '-1' }, 'Status code must be an integer from 0 to 65535: -1'],
    [{ statusCode: '1.5' }, 'Status code must be an integer from 0 to 65535: 1.5'],
    [{ statusCode: '65536' }, 'Status code must be an integer from 0 to 65535: 65536'],
    [
      { startedAfter: '2025-04-02T00:00', startedBefore: '2025-04-01T00:00' },
      'Started before must be later than started after.'
    ]
  ] satisfies [Partial<RequestForm>, string][])('rejects invalid filters %o', (fields, error) => {
    expect(requestProblem({ ...blank, ...fields })).toBe(error);
  });

  it('round trips multi-tag attribution filters with match mode and session_id', () => {
    const source = new URLSearchParams();
    source.set('session_id', 'sess-42');
    source.append('attribution', 'team=core');
    source.append('attribution', 'env=prod');
    source.set('attribution_match', 'any');

    const state = requestUrl.state(source);
    expect(requestProblem(state, true)).toBeNull();
    expect(state.applied).toMatchObject({
      session_id: 'sess-42',
      attribution: ['team=core', 'env=prod'],
      attribution_match: 'any'
    });
    const serialized = requestSearch(state.applied);
    expect(requestUrl.state(new URLSearchParams(serialized)).applied).toEqual(state.applied);
  });

  it('drops a legacy attribution filter when its row is removed while preserving feedback', () => {
    const state = requestUrl.state(
      new URLSearchParams('attribution_key=team&attribution_value=ops&has_feedback=false')
    );
    state.attributions = [];
    expect(requestSearch(requestFilters(state, state.applied))).toBe('has_feedback=false');
  });

  it('accepts the upper status-code boundary', () => {
    expect(requestProblem({ ...blank, statusCode: '65535' })).toBeNull();
    expect(requestFilters({ ...blank, statusCode: '65535' }).status_code).toBe(65535);
  });

  it('round trips status_class, trace_id, and request_id in URL search parameters', () => {
    const traceId = '0123456789abcdef0123456789abcdef';
    const source = new URLSearchParams({ status_class: 'errors', trace_id: traceId.toUpperCase(), request_id: id });
    const state = requestUrl.state(source);

    expect(state.applied).toMatchObject({ status_class: 'errors', trace_id: traceId, request_id: id });
    expect(requestProblem(state, true)).toBeNull();
    const serialized = requestSearch(state.applied);
    expect(serialized).toContain('status_class=errors');
    expect(serialized).toContain(`trace_id=${traceId}`);
    expect(serialized).toContain(`request_id=${id}`);
    expect(requestUrl.state(new URLSearchParams(serialized)).applied).toEqual(state.applied);
  });

  it.each([
    [{ statusClass: '3xx' }, 'Unknown status class: 3xx'],
    [{ statusClass: 'errors', statusCode: '502' }, 'Use either a status preset or an exact status code, not both.'],
    [{ traceId: 'not-hex' }, 'Trace ID must be a 32-character hexadecimal string: not-hex'],
    [
      { traceId: '0123456789abcdef0123456789abcdeg' },
      'Trace ID must be a 32-character hexadecimal string: 0123456789abcdef0123456789abcdeg'
    ],
    [{ requestId: 'not-a-uuid' }, 'Request ID must be a valid UUID: not-a-uuid']
  ] satisfies [Partial<RequestForm>, string][])('rejects invalid status class or ID filter %o', (fields, error) => {
    expect(requestProblem({ ...blank, ...fields })).toBe(error);
  });

  it('round trips cache_result in URL search parameters and rejects unknown values', () => {
    for (const value of ['any_hit', 'hit', 'semantic-hit', 'miss', 'bypass'] as const) {
      const source = new URLSearchParams({ cache_result: value.toUpperCase() });
      const state = requestUrl.state(source);
      expect(state.applied.cache_result).toBe(value);
      expect(requestProblem(state, true)).toBeNull();
      const serialized = requestSearch(state.applied);
      expect(serialized).toContain(`cache_result=${value}`);
      expect(requestUrl.state(new URLSearchParams(serialized)).applied).toEqual(state.applied);
    }

    expect(requestProblem({ ...blank, cacheResult: 'unknown' })).toBe('Unknown cache status: unknown');
  });

  it('round trips has_feedback, feedback_min, and feedback_max in URL search parameters', () => {
    const source = new URLSearchParams({ has_feedback: 'true', feedback_min: '-1.5', feedback_max: '4.5' });
    const state = requestUrl.state(source);

    expect(state.applied).toMatchObject({ has_feedback: true, feedback_min: -1.5, feedback_max: 4.5 });
    expect(requestProblem(state, true)).toBeNull();
    const serialized = requestSearch(state.applied);
    expect(serialized).toContain('has_feedback=true');
    expect(serialized).toContain('feedback_min=-1.5');
    expect(serialized).toContain('feedback_max=4.5');
    expect(requestUrl.state(new URLSearchParams(serialized)).applied).toEqual(state.applied);
  });

  it.each([
    [{ hasFeedback: 'maybe' }, 'Unknown feedback filter: maybe'],
    [{ feedbackMin: '-11' }, 'Feedback min score must be a number from -10 to 10: -11'],
    [{ feedbackMax: '11' }, 'Feedback max score must be a number from -10 to 10: 11'],
    [{ feedbackMin: '5', feedbackMax: '2' }, 'Feedback min score must be less than or equal to max score.'],
    [{ hasFeedback: 'false', feedbackMin: '0' }, 'Feedback score range cannot be combined with Without feedback.'],
    [{ search: 'a'.repeat(201) }, 'Payload search must be at most 200 characters.'],
    [{ hasPayload: 'maybe' }, 'Unknown local payload filter: maybe'],
    [{ hasPayload: 'false', search: 'refund' }, 'Payload search cannot be combined with Without local payload.']
  ] satisfies [Partial<RequestForm>, string][])('rejects invalid feedback or payload filter %o', (fields, error) => {
    expect(requestProblem({ ...blank, ...fields })).toBe(error);
  });

  it('round trips search and has_payload in URL search parameters', () => {
    const source = new URLSearchParams({ search: 'guardrail blocked', has_payload: 'true' });
    const state = requestUrl.state(source);

    expect(state.applied).toMatchObject({ search: 'guardrail blocked', has_payload: true });
    expect(requestProblem(state, true)).toBeNull();
    const serialized = requestSearch(state.applied);
    expect(serialized).toContain('search=guardrail+blocked');
    expect(serialized).toContain('has_payload=true');
    expect(requestUrl.state(new URLSearchParams(serialized)).applied).toEqual(state.applied);
  });

  it('round trips guardrail_id and guardrail_outcome in URL search parameters and rejects invalid values', () => {
    for (const outcome of [
      'monitored',
      'redacted',
      'masked',
      'annotated',
      'failed_open',
      'failed_closed',
      'blocked',
      'passed',
      'skipped'
    ]) {
      const source = new URLSearchParams({ guardrail_id: 'pii-check:v1', guardrail_outcome: outcome.toUpperCase() });
      const state = requestUrl.state(source);
      expect(state.applied).toMatchObject({ guardrail_id: 'pii-check:v1', guardrail_outcome: outcome });
      expect(requestProblem(state, true)).toBeNull();
      const serialized = requestSearch(state.applied);
      expect(serialized).toContain('guardrail_id=pii-check%3Av1');
      expect(serialized).toContain(`guardrail_outcome=${outcome}`);
      expect(requestUrl.state(new URLSearchParams(serialized)).applied).toEqual(state.applied);
    }

    expect(requestProblem({ ...blank, guardrailId: 'bad check!' })).toBe('Invalid guardrail ID: bad check!');
    expect(requestProblem({ ...blank, guardrailOutcome: 'unknown' })).toBe('Unknown guardrail outcome: unknown');
  });

  it('round trips view=traces and view=sessions, omits default requests view, and rejects unknown views', () => {
    for (const view of ['traces', 'sessions'] as const) {
      const state = requestUrl.state(new URLSearchParams({ view: view.toUpperCase(), status_class: 'errors' }));
      expect(state.applied).toMatchObject({ view, status_class: 'errors' });
      expect(requestProblem(state, true)).toBeNull();
      const serialized = requestSearch(state.applied);
      expect(serialized).toContain(`view=${view}`);
      expect(serialized).toContain('status_class=errors');
      expect(requestUrl.state(new URLSearchParams(serialized)).applied).toEqual(state.applied);
    }

    const defaultState = requestUrl.state(new URLSearchParams({ view: 'requests', route: 'chat' }));
    expect(defaultState.applied.view).toBeUndefined();
    expect(requestSearch(defaultState.applied)).toBe('route=chat');
    expect(requestProblem(defaultState, true)).toBeNull();

    expect(requestProblem({ ...blank, view: 'invalid' })).toBe('Unknown view: invalid');
  });

  it('preserves active query filters in sessionDrilldownSearch and restores Sessions view in sessionsReturnSearch', () => {
    const source = new URLSearchParams();
    source.set('view', 'sessions');
    source.set('project_id', id);
    source.set('route', 'support-chat');
    source.set('model', 'gpt-4.1');
    source.set('status_class', 'errors');
    source.set('started_after', '2026-05-01T00:00:00Z');
    source.set('started_before', '2026-05-02T00:00:00Z');
    source.append('attribution', 'team=core');
    source.append('attribution', 'session=other-sess');

    const state = requestUrl.state(source);
    const drilldown = sessionDrilldownSearch(state.applied, 'sess-42', { fromSessions: true });
    const drilldownParams = new URLSearchParams(drilldown);

    expect(drilldownParams.get('view')).toBeNull();
    expect(drilldownParams.get('session_id')).toBe('sess-42');
    expect(drilldownParams.get('from')).toBe('sessions');
    expect(drilldownParams.get('project_id')).toBe(id);
    expect(drilldownParams.get('route')).toBe('support-chat');
    expect(drilldownParams.get('model')).toBe('gpt-4.1');
    expect(drilldownParams.get('status_class')).toBe('errors');
    expect(drilldownParams.get('started_after')).toBe('2026-05-01T00:00:00Z');
    expect(drilldownParams.get('started_before')).toBe('2026-05-02T00:00:00Z');
    expect(drilldownParams.getAll('attribution')).toEqual(['team=core']);

    const drilledState = requestUrl.state(drilldownParams);
    expect(requestProblem(drilledState, false, drilledState.applied)).toBeNull();
    expect(requestUrl.search(drilldownParams)).toBe(drilldown);
    expect(drilledState.applied.from).toBe('sessions');
    expect(apiRequestFilters(drilledState.applied)).not.toHaveProperty('from');
    expect(apiRequestFilters(drilledState.applied)).not.toHaveProperty('view');

    const backSearch = sessionsReturnSearch(drilledState.applied);
    const backParams = new URLSearchParams(backSearch);
    expect(backParams.get('view')).toBe('sessions');
    expect(backParams.get('session_id')).toBeNull();
    expect(backParams.get('from')).toBeNull();
    expect(backParams.get('project_id')).toBe(id);
    expect(backParams.get('route')).toBe('support-chat');
    expect(backParams.get('model')).toBe('gpt-4.1');
    expect(backParams.get('status_class')).toBe('errors');
    expect(backParams.getAll('attribution')).toEqual(['team=core']);
  });

  it('drops from=sessions when session_id is absent or view is not requests', () => {
    expect(requestUrl.state(new URLSearchParams('from=sessions')).applied.from).toBeUndefined();
    expect(
      requestUrl.state(new URLSearchParams('view=sessions&session_id=s1&from=sessions')).applied.from
    ).toBeUndefined();
    expect(requestUrl.state(new URLSearchParams('session_id=s1&from=other')).applied.from).toBeUndefined();
  });

  it('builds traceWaterfallSearch and validates local requests return links while rejecting external redirects', () => {
    expect(traceWaterfallSearch({ projectId: 'proj-1', returnSearch: 'view=traces&project_id=proj-1' })).toBe(
      'project_id=proj-1&return=view%3Dtraces%26project_id%3Dproj-1'
    );
    expect(traceWaterfallSearch({ projectId: '', returnSearch: '' })).toBe('');

    expect(parseRequestsReturnLink('view=traces&project_id=proj-1&status_class=errors')).toEqual({
      search: 'view=traces&project_id=proj-1&status_class=errors',
      label: 'Back to traces'
    });
    expect(parseRequestsReturnLink('view=sessions&route=support-chat')).toEqual({
      search: 'view=sessions&route=support-chat',
      label: 'Back to sessions'
    });
    expect(parseRequestsReturnLink('status_class=errors&route=support-chat')).toEqual({
      search: 'route=support-chat&status_class=errors',
      label: 'Back to requests'
    });
    expect(parseRequestsReturnLink('')).toEqual({ search: '', label: 'Back to requests' });
    expect(parseRequestsReturnLink(undefined)).toBeNull();

    for (const unsafe of [
      'https://evil.example/phish',
      'http://evil.example',
      '//evil.example/requests',
      '/admin?view=traces',
      '\\evil.example',
      'javascript:alert(1)',
      'unknown_param=1',
      'view=invalid'
    ]) {
      expect(parseRequestsReturnLink(unsafe)).toBeNull();
    }
  });
});
