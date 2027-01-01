import { createQuery } from '@tanstack/svelte-query';
import { getAllContexts, mount, unmount } from 'svelte';
import { describe, expect, it, onTestFinished, vi } from 'vitest';
import { listRequests, requestQueries } from '#lib/domain/requests/api.js';
import { json, routes, serve } from '#lib/session/test/transport.js';
import { accessibleName, labelContentNameMismatches, visibleLabel } from '#test/a11y.js';
import { eventually } from '#test/eventually.js';
import { clickButton, findButton, mountState } from '#test/mount.js';
import RequestResultsList from './RequestResultsList.svelte';
import { requestUrl } from './requestListState.js';

vi.mock('$app/paths', () => ({ resolve: (path: string) => (path.startsWith('/') ? path : `/${path}`) }));
vi.mock('$app/state', () => ({ page: { url: new URL('http://console.test/requests?status_code=200') } }));

const sampleRequests = [
  {
    id: 'req-1',
    route: 'support-chat',
    operation: 'generation',
    surface: 'openai-chat',
    status_code: 200,
    error_class: '',
    attempt_count: 1,
    first_byte_ms: 120,
    total_latency_ms: 480,
    input_tokens: 120,
    output_tokens: 45,
    cached_input_tokens: 0,
    cache_write_input_tokens: 0,
    estimated_cost: '0.0012',
    currency: 'USD',
    unpriced: false,
    usage_complete: true,
    payload_captured: false,
    started_at: '2026-01-01T12:00:00Z',
    completed_at: '2026-01-01T12:00:01Z'
  },
  {
    id: 'req-2',
    route: 'billing-summary',
    operation: 'generation',
    surface: 'openai-responses',
    status_code: 502,
    error_class: 'upstream_error',
    attempt_count: 2,
    first_byte_ms: 250,
    total_latency_ms: 910,
    input_tokens: 300,
    output_tokens: 0,
    cached_input_tokens: 10,
    cache_write_input_tokens: 0,
    estimated_cost: '0.0005',
    currency: 'USD',
    unpriced: false,
    usage_complete: true,
    payload_captured: true,
    started_at: '2026-01-01T12:05:00Z',
    completed_at: '2026-01-01T12:05:01Z'
  }
];

describe('RequestResultsList session refresh', () => {
  it.each([undefined, 'older'])('refreshes session totals with the request page at cursor %s', async (cursor) => {
    vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval'] });
    onTestFinished(() => {
      vi.useRealTimers();
    });
    const listState = requestUrl.state(new URLSearchParams('session_id=sess-42&status_code=200'));
    listState.cursor = cursor;
    let count = 4;
    const page = vi.fn(() => ({ items: [sampleRequests[0]], next_cursor: null }));
    const summary = vi.fn((request: Request) => {
      expect(new URL(request.url).searchParams.get('status_code')).toBe('200');
      return { request_count: count };
    });
    serve(routes({ 'GET /api/v1/requests': page, 'GET /api/v1/sessions/sess-42/summary': summary }), ['read', 'usage']);
    const { target, value: component } = mountState(({ target }) => {
      const requests = createQuery(() => requestQueries.page(listState.applied, cursor, 10_000));
      return mount(RequestResultsList, {
        target,
        props: {
          requests,
          listState,
          queryProblem: null,
          exporting: false,
          exportError: '',
          pollInterval: 10_000,
          onPollChange: () => {},
          onExport: () => {}
        },
        context: getAllContexts()
      });
    });
    onTestFinished(() => unmount(component));

    await eventually(() => expect(target.textContent).toContain('Showing 1 of 4'));
    count = 5;
    await vi.advanceTimersByTimeAsync(10_000);
    const expected = cursor ? 1 : 2;
    await eventually(() => {
      expect(target.textContent).toContain(cursor ? 'Showing 1 of 4' : 'Showing 1 of 5');
      expect(findButton(target, 'Refresh')?.hasAttribute('aria-busy')).toBe(false);
    });
    expect(page).toHaveBeenCalledTimes(expected);
    expect(summary).toHaveBeenCalledTimes(expected);
    count = 6;
    clickButton(target, 'Refresh');
    await eventually(() => expect(target.textContent).toContain('Showing 1 of 6'));
    expect(page).toHaveBeenCalledTimes(expected + 1);
    expect(summary).toHaveBeenCalledTimes(expected + 1);
  });

  it('mounts SessionTimeline and starts session summary fetch while requests query is still pending', async () => {
    const listState = requestUrl.state(new URLSearchParams('session_id=sess-parallel'));
    let resolveRequests!: (response: Response) => void;
    const pendingRequests = new Promise<Response>((resolve) => {
      resolveRequests = resolve;
    });

    const page = vi.fn(() => pendingRequests);
    const summary = vi.fn(() =>
      json({
        session_id: 'sess-parallel',
        request_count: 3,
        error_count: 0,
        total_latency_ms: 900,
        avg_latency_ms: 300,
        max_latency_ms: 480,
        input_tokens: 240,
        output_tokens: 90,
        cached_input_tokens: 0,
        cache_write_input_tokens: 0,
        estimated_cost: '0.0024',
        currency: 'USD',
        unpriced_count: 0
      })
    );
    serve(routes({ 'GET /api/v1/requests': page, 'GET /api/v1/sessions/sess-parallel/summary': summary }), [
      'read',
      'usage'
    ]);

    const { target, value: component } = mountState(({ target }) => {
      const requests = createQuery(() => requestQueries.page(listState.applied));
      return mount(RequestResultsList, {
        target,
        props: {
          requests,
          listState,
          queryProblem: null,
          exporting: false,
          exportError: '',
          pollInterval: false,
          onPollChange: () => {},
          onExport: () => {}
        },
        context: getAllContexts()
      });
    });
    onTestFinished(() => unmount(component));

    // Session summary must be requested and rendered before GET /api/v1/requests resolves.
    await eventually(() => {
      expect(page).toHaveBeenCalledTimes(1);
      expect(summary).toHaveBeenCalledTimes(1);
      expect(target.textContent).toContain('sess-parallel');
      expect(target.textContent).toContain('3 requests');
    });

    // Now resolve the requests page and confirm the table populates and page scope updates.
    resolveRequests(json({ items: [sampleRequests[0]], next_cursor: null }));
    await eventually(() => {
      expect(target.querySelectorAll('.desktop-results tbody tr')).toHaveLength(1);
      expect(target.textContent).toContain('Showing 1 of 3');
    });
  });
});

describe('RequestResultsList accessible names', () => {
  it('aligns mobile card and desktop table link accessible names with visible labels', async () => {
    serve(() => json({ items: sampleRequests, next_cursor: null }), ['read', 'usage']);
    const listState = requestUrl.state(new URLSearchParams('status_code=200'));

    const { target, value: component } = mountState(
      ({ target }) => {
        const requests = createQuery(() => ({
          queryKey: ['requests', 'populated-mobile'],
          queryFn: ({ signal }) => listRequests({ limit: 50 }, signal)
        }));
        return mount(RequestResultsList, {
          target,
          props: {
            requests,
            listState,
            queryProblem: null,
            exporting: false,
            exportError: '',
            pollInterval: false,
            onPollChange: () => {},
            onExport: () => {}
          },
          context: getAllContexts()
        });
      },
      { attach: true }
    );
    onTestFinished(() => unmount(component));

    await eventually(() => {
      expect(target.querySelectorAll('.mobile-results li')).toHaveLength(2);
    });

    const desktopLinks = [...target.querySelectorAll<HTMLAnchorElement>('.desktop-results a.table-link')];
    expect(desktopLinks).toHaveLength(2);
    for (const [index, link] of desktopLinks.entries()) {
      const id = sampleRequests[index].id;
      expect(visibleLabel(link)).toBe('View');
      expect(accessibleName(link)).toBe(`View request ${id}`);
      expect(accessibleName(link).startsWith(visibleLabel(link))).toBe(true);
    }

    const mobileLinks = [...target.querySelectorAll<HTMLAnchorElement>('.mobile-results a')];
    expect(mobileLinks).toHaveLength(2);
    for (const [index, link] of mobileLinks.entries()) {
      const id = sampleRequests[index].id;
      expect(visibleLabel(link)).toBe('View timeline');
      expect(accessibleName(link)).toBe(`View timeline for request ${id}`);
      expect(accessibleName(link).startsWith(visibleLabel(link))).toBe(true);
    }

    expect(labelContentNameMismatches(target)).toEqual([]);
  });

  it('renders compact cache_result badges in desktop and mobile rows when present', async () => {
    const withCache = [
      { ...sampleRequests[0], cache_result: 'semantic-hit' },
      { ...sampleRequests[1], cache_result: 'bypass' }
    ];
    serve(() => json({ items: withCache, next_cursor: null }), ['read', 'usage']);
    const listState = requestUrl.state(new URLSearchParams());

    const { target, value: component } = mountState(
      ({ target }) => {
        const requests = createQuery(() => ({
          queryKey: ['requests', 'cache-badges'],
          queryFn: ({ signal }) => listRequests({ limit: 50 }, signal)
        }));
        return mount(RequestResultsList, {
          target,
          props: {
            requests,
            listState,
            queryProblem: null,
            exporting: false,
            exportError: '',
            pollInterval: false,
            onPollChange: () => {},
            onExport: () => {}
          },
          context: getAllContexts()
        });
      },
      { attach: true }
    );
    onTestFinished(() => unmount(component));

    await eventually(() => {
      const desktopBadges = [...target.querySelectorAll('.desktop-results .badge')].map((el) => el.textContent?.trim());
      expect(desktopBadges).toContain('Cache: semantic-hit');
      expect(desktopBadges).toContain('Cache: bypass');
    });

    const mobileBadges = [...target.querySelectorAll('.mobile-results .badge')].map((el) => el.textContent?.trim());
    expect(mobileBadges).toContain('Cache: semantic-hit');
    expect(mobileBadges).toContain('Cache: bypass');
  });

  it('renders feedback score badges and triggers Export JSONL', async () => {
    const withFeedback = [
      { ...sampleRequests[0], feedback_count: 2, feedback_score: 0.75 },
      { ...sampleRequests[1], feedback_count: 1, feedback_score: -1 }
    ];
    const onExportJsonl = vi.fn();
    serve(() => json({ items: withFeedback, next_cursor: null }), ['read', 'usage']);
    const listState = requestUrl.state(new URLSearchParams());

    const { target, value: component } = mountState(
      ({ target }) => {
        const requests = createQuery(() => ({
          queryKey: ['requests', 'feedback-badges'],
          queryFn: ({ signal }) => listRequests({ limit: 50 }, signal)
        }));
        return mount(RequestResultsList, {
          target,
          props: {
            requests,
            listState,
            queryProblem: null,
            exporting: false,
            exportingJsonl: false,
            exportError: '',
            pollInterval: false,
            onPollChange: () => {},
            onExport: () => {},
            onExportJsonl
          },
          context: getAllContexts()
        });
      },
      { attach: true }
    );
    onTestFinished(() => unmount(component));

    await eventually(() => {
      const desktopBadges = [...target.querySelectorAll('.desktop-results .badge')].map((el) => el.textContent?.trim());
      expect(desktopBadges).toContain('+0.75');
      expect(desktopBadges).toContain('-1');
    });

    clickButton(target, 'Export JSONL');
    expect(onExportJsonl).toHaveBeenCalledTimes(1);
    expect(labelContentNameMismatches(target)).toEqual([]);
  });

  it('renders Trace links, clickable session links, and inline relative latency bars only when session filter is active', async () => {
    const traceId = 'abcdef0123456789abcdef0123456789';
    const withTraceAndSession = [
      { ...sampleRequests[0], trace_id: traceId, session_id: 'sess_9f2a4c81' },
      { ...sampleRequests[1], trace_id: null, session_id: 'sess_9f2a4c81' }
    ];
    const onClearSession = vi.fn();
    serve(
      routes({
        'GET /api/v1/requests': () => json({ items: withTraceAndSession, next_cursor: null }),
        'GET /api/v1/sessions/sess_9f2a4c81/summary': () =>
          json({
            session_id: 'sess_9f2a4c81',
            request_count: 2,
            error_count: 1,
            total_latency_ms: 1390,
            avg_latency_ms: 695,
            max_latency_ms: 910,
            input_tokens: 420,
            output_tokens: 45,
            cached_input_tokens: 10,
            cache_write_input_tokens: 0,
            estimated_cost: '0.0017',
            currency: 'USD',
            unpriced_count: 0
          })
      }),
      ['read', 'usage']
    );

    const listState = requestUrl.state(new URLSearchParams('session_id=sess_9f2a4c81'));
    const { target, value: component } = mountState(
      ({ target }) => {
        const requests = createQuery(() => requestQueries.page(listState.applied));
        return mount(RequestResultsList, {
          target,
          props: {
            requests,
            listState,
            queryProblem: null,
            exporting: false,
            exportError: '',
            pollInterval: false,
            onPollChange: () => {},
            onClearSession,
            onExport: () => {}
          },
          context: getAllContexts()
        });
      },
      { attach: true }
    );
    onTestFinished(() => unmount(component));

    await eventually(() => {
      expect(target.querySelectorAll('.desktop-results tbody tr')).toHaveLength(2);
      expect(target.textContent).toContain('2 requests');
    });

    // No duplicate session list
    expect(target.querySelector('ol.session-list')).toBeNull();

    // Direct Trace link present only for row with trace_id (desktop + mobile)
    const desktopTraceLinks = target.querySelectorAll<HTMLAnchorElement>(
      `.desktop-results a[href="/traces/${traceId}?return=session_id%3Dsess_9f2a4c81"]`
    );
    expect(desktopTraceLinks).toHaveLength(1);
    expect(visibleLabel(desktopTraceLinks[0])).toBe('Trace');
    expect(accessibleName(desktopTraceLinks[0])).toBe('Trace request req-1');

    const mobileTraceLinks = target.querySelectorAll<HTMLAnchorElement>(
      `.mobile-results a[href="/traces/${traceId}?return=session_id%3Dsess_9f2a4c81"]`
    );
    expect(mobileTraceLinks).toHaveLength(1);
    expect(visibleLabel(mobileTraceLinks[0])).toBe('Trace');
    expect(accessibleName(mobileTraceLinks[0])).toBe('Trace request req-1');

    // Clickable session links in desktop table and mobile cards
    const desktopSessionLinks = target.querySelectorAll<HTMLAnchorElement>(
      '.desktop-results a.session-link[href="/requests?session_id=sess_9f2a4c81"]'
    );
    expect(desktopSessionLinks).toHaveLength(2);

    // Inline relative latency bars appear on active session filter (error row uses error fill)
    const desktopBars = target.querySelectorAll<HTMLElement>('.desktop-results .latency-fill');
    expect(desktopBars).toHaveLength(2);
    expect(desktopBars[0].classList.contains('latency-fill-error')).toBe(false);
    expect(desktopBars[1].classList.contains('latency-fill-error')).toBe(true);

    // Clear session button invokes callback
    clickButton(target, 'Clear session');
    expect(onClearSession).toHaveBeenCalledTimes(1);

    expect(labelContentNameMismatches(target)).toEqual([]);
  });

  it('renders attempts, incomplete usage warning, feedback tooltip, and cache write label consistently on mobile cards', async () => {
    const parityRequests = [
      {
        ...sampleRequests[0],
        attempt_count: 1,
        cache_write_input_tokens: 24,
        usage_complete: false,
        feedback_count: 2,
        feedback_score: 0.75
      },
      {
        ...sampleRequests[1],
        attempt_count: 3,
        cache_write_input_tokens: 0,
        usage_complete: true,
        feedback_count: 1,
        feedback_score: -1
      }
    ];
    serve(() => json({ items: parityRequests, next_cursor: null }), ['read', 'usage']);
    const listState = requestUrl.state(new URLSearchParams());

    const { target, value: component } = mountState(
      ({ target }) => {
        const requests = createQuery(() => ({
          queryKey: ['requests', 'mobile-parity'],
          queryFn: ({ signal }) => listRequests({ limit: 50 }, signal)
        }));
        return mount(RequestResultsList, {
          target,
          props: {
            requests,
            listState,
            queryProblem: null,
            exporting: false,
            exportError: '',
            pollInterval: false,
            onPollChange: () => {},
            onExport: () => {}
          },
          context: getAllContexts()
        });
      },
      { attach: true }
    );
    onTestFinished(() => unmount(component));

    await eventually(() => {
      expect(target.querySelectorAll('.mobile-results li')).toHaveLength(2);
    });

    const cards = [...target.querySelectorAll<HTMLLIElement>('.mobile-results li')];
    const cardDefinitionMap = (card: HTMLLIElement) => {
      const entries = new Map<string, HTMLElement>();
      for (const group of card.querySelectorAll('dl > div')) {
        const term = group.querySelector('dt')?.textContent?.trim();
        const detail = group.querySelector<HTMLElement>('dd');
        if (term && detail) entries.set(term, detail);
      }
      return entries;
    };

    const firstCard = cardDefinitionMap(cards[0]);
    expect(firstCard.get('Attempts')?.textContent?.trim()).toBe('1');
    expect(firstCard.get('Cost')?.querySelector('.warning-text')?.textContent?.trim()).toBe('Incomplete usage');
    expect(firstCard.get('Tokens')?.textContent).toContain('24 cache write');

    const firstFeedbackBadge = firstCard.get('Feedback')?.querySelector<HTMLElement>('.badge');
    expect(firstFeedbackBadge?.textContent?.trim()).toBe('+0.75');
    expect(firstFeedbackBadge?.getAttribute('title')).toBe('Weighted average score across 2 feedback entries');
    expect(firstCard.get('Feedback')?.textContent).toContain('2 scores');

    const secondCard = cardDefinitionMap(cards[1]);
    expect(secondCard.get('Attempts')?.textContent?.trim()).toBe('3');
    expect(secondCard.get('Cost')?.querySelector('.warning-text')).toBeNull();

    const secondFeedbackBadge = secondCard.get('Feedback')?.querySelector<HTMLElement>('.badge');
    expect(secondFeedbackBadge?.textContent?.trim()).toBe('-1');
    expect(secondFeedbackBadge?.getAttribute('title')).toBe('Weighted average score across 1 feedback entry');
    expect(secondCard.get('Feedback')?.textContent).toContain('1 score');

    // Desktop table uses the same cache write token label
    const desktopRow = target.querySelector('.desktop-results tbody tr');
    expect(desktopRow?.textContent).toContain('24 cache write');

    expect(labelContentNameMismatches(target)).toEqual([]);
  });

  it('renders LiveRefreshControl with Off/10s/30s cadences, Last checked timestamp, pauseReason on older pages, and refresh announcements', async () => {
    serve(() => json({ items: sampleRequests, next_cursor: null }), ['read', 'usage']);
    const listState = $state(requestUrl.state(new URLSearchParams()));
    const onPollChange = vi.fn();

    const { target, value: component } = mountState(
      ({ target }) => {
        const requests = createQuery(() => ({
          queryKey: ['requests', 'live-refresh-control'],
          queryFn: ({ signal }) => listRequests({ limit: 50 }, signal)
        }));
        return mount(RequestResultsList, {
          target,
          props: {
            requests,
            listState,
            queryProblem: null,
            exporting: false,
            exportError: '',
            pollInterval: 10_000,
            onPollChange,
            onExport: () => {}
          },
          context: getAllContexts()
        });
      },
      { attach: true }
    );
    onTestFinished(() => unmount(component));

    await eventually(() => {
      const status = target.querySelector('.live-refresh-status');
      expect(status?.textContent).toContain('Refreshes every 10 seconds.');
      expect(status?.textContent).toContain('Last checked');
    });

    const radios = [...target.querySelectorAll<HTMLInputElement>('.live-refresh input[type="radio"]')];
    expect(radios.map((input) => input.closest('label')?.textContent?.trim())).toEqual(['Off', '10s', '30s']);
    expect(radios[1].checked).toBe(true);

    radios[2].click();
    expect(onPollChange).toHaveBeenLastCalledWith(30_000);

    const liveRegion = target.querySelector('.live-refresh [role="status"]');
    listState.cursor = 'older-page-cursor';
    await eventually(() => {
      const status = target.querySelector('.live-refresh-status');
      expect(status?.textContent).toContain('Live paused on older page.');
      expect(liveRegion?.textContent).toBe('Live paused on older page.');
      expect(status?.textContent).toContain('Last checked');
    });

    listState.cursor = '';
    await eventually(() => expect(liveRegion?.textContent).toBe('Refreshes every 10 seconds.'));
    clickButton(target, 'Refresh');
    await eventually(() => {
      expect(liveRegion?.textContent).toContain('Refreshed. Last checked');
    });
  });

  it('forwards active project_id query parameter into trace links', async () => {
    const withTrace = [{ ...sampleRequests[0], trace_id: '0123456789abcdef0123456789abcdef' }];
    serve(() => json({ items: withTrace, next_cursor: null }), ['read', 'usage']);
    const listState = requestUrl.state(new URLSearchParams('project_id=proj-alpha'));

    const { target, value: component } = mountState(
      ({ target }) => {
        const requests = createQuery(() => ({
          queryKey: ['requests', 'trace-project-id'],
          queryFn: ({ signal }) => listRequests({ limit: 50, project_id: 'proj-alpha' }, signal)
        }));
        return mount(RequestResultsList, {
          target,
          props: {
            requests,
            listState,
            queryProblem: null,
            exporting: false,
            exportError: '',
            pollInterval: false,
            onPollChange: () => {},
            onExport: () => {}
          },
          context: getAllContexts()
        });
      },
      { attach: true }
    );
    onTestFinished(() => unmount(component));

    await eventually(() => {
      const traceLink = target.querySelector<HTMLAnchorElement>('.desktop-results a[aria-label="Trace request req-1"]');
      expect(traceLink?.getAttribute('href')).toBe(
        '/traces/0123456789abcdef0123456789abcdef?project_id=proj-alpha&return=project_id%3Dproj-alpha'
      );
    });
  });

  it('preserves active filters on inline session links and shows Back to sessions when from=sessions', async () => {
    const withSession = [{ ...sampleRequests[0], session_id: 'sess-alpha' }];
    serve(
      routes({
        'GET /api/v1/requests': () => json({ items: withSession, next_cursor: null }),
        'GET /api/v1/sessions/sess-alpha/summary': () =>
          json({
            session_id: 'sess-alpha',
            request_count: 1,
            error_count: 0,
            total_latency_ms: 480,
            avg_latency_ms: 480,
            max_latency_ms: 480,
            input_tokens: 120,
            output_tokens: 45,
            cached_input_tokens: 0,
            cache_write_input_tokens: 0,
            estimated_cost: '0.0012',
            currency: 'USD',
            unpriced_count: 0
          })
      }),
      ['read', 'usage']
    );
    const listState = requestUrl.state(
      new URLSearchParams(
        'project_id=proj-alpha&route=support-chat&model=gpt-4.1&status_class=errors&session_id=sess-alpha&from=sessions&attribution=team%3Dcore'
      )
    );

    const { target, value: component } = mountState(
      ({ target }) => {
        const requests = createQuery(() => requestQueries.page(listState.applied));
        return mount(RequestResultsList, {
          target,
          props: {
            requests,
            listState,
            queryProblem: null,
            exporting: false,
            exportError: '',
            pollInterval: false,
            onPollChange: () => {},
            onClearSession: () => {},
            onExport: () => {}
          },
          context: getAllContexts()
        });
      },
      { attach: true }
    );
    onTestFinished(() => unmount(component));

    await eventually(() => {
      const sessionLink = target.querySelector<HTMLAnchorElement>('.desktop-results a.session-link');
      expect(sessionLink).not.toBeNull();
      const parsed = new URL(sessionLink!.getAttribute('href')!, 'http://console.test');
      expect(parsed.searchParams.get('session_id')).toBe('sess-alpha');
      expect(parsed.searchParams.get('project_id')).toBe('proj-alpha');
      expect(parsed.searchParams.get('route')).toBe('support-chat');
      expect(parsed.searchParams.get('model')).toBe('gpt-4.1');
      expect(parsed.searchParams.get('status_class')).toBe('errors');
      expect(parsed.searchParams.get('from')).toBe('sessions');
      expect(parsed.searchParams.getAll('attribution')).toEqual(['team=core']);

      const backLink = target.querySelector<HTMLAnchorElement>('.session-actions a');
      expect(backLink?.textContent?.trim()).toBe('Back to sessions');
      const backUrl = new URL(backLink!.getAttribute('href')!, 'http://console.test');
      expect(backUrl.pathname).toBe('/requests');
      expect(backUrl.searchParams.get('view')).toBe('sessions');
      expect(backUrl.searchParams.get('session_id')).toBeNull();
      expect(backUrl.searchParams.get('from')).toBeNull();
      expect(backUrl.searchParams.get('project_id')).toBe('proj-alpha');
      expect(backUrl.searchParams.get('route')).toBe('support-chat');
      expect(backUrl.searchParams.get('model')).toBe('gpt-4.1');
      expect(backUrl.searchParams.get('status_class')).toBe('errors');
      expect(backUrl.searchParams.getAll('attribution')).toEqual(['team=core']);
    });
  });
});
