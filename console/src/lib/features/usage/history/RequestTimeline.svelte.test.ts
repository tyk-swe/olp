import { createQuery } from '@tanstack/svelte-query';
import { getAllContexts, mount, unmount } from 'svelte';
import { expect, it, onTestFinished } from 'vitest';
import { json, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { clickButton, mountState } from '#test/mount.js';
import { getRequest } from './api.js';
import RequestTimeline from './RequestTimeline.svelte';

it.each([
  ['bypass', 'no_store', ' · Caller opted out (no-store)'],
  ['miss', 'refresh', ' · Caller requested a refresh (no-cache)'],
  ['bypass', 'multiple_choices', ' · More than one response choice'],
  ['bypass', 'backend_unavailable', ' · Cache backend unavailable'],
  ['bypass', undefined, ' · Reason not recorded'],
  ['miss', undefined, ''],
  ['hit', undefined, '']
])(
  'shows the %s result with reason %s only when appropriate',
  async (result, reason, suffix) => {
    serve(
      () =>
        json({
          cache_result: result,
          cache_lookup_reason: reason,
          attempts: []
        }),
      ['read', 'usage']
    );
    const { target, value: component } = mountState(({ target }) => {
      const detail = createQuery(() => ({
        queryKey: ['request', result, reason],
        queryFn: () => getRequest('request-id')
      }));
      return mount(RequestTimeline, {
        target,
        props: { detail },
        context: getAllContexts()
      });
    });
    onTestFinished(() => unmount(component));
    await eventually(() =>
      expect(target.querySelector('p.muted')?.textContent?.trim()).toBe(
        `Response cache: ${result}${suffix}`
      )
    );
  }
);

it('shows why a timeline did not load and loads it on retry', async () => {
  let reachable = false;
  serve(
    () =>
      reachable
        ? json({ cache_result: 'hit', attempts: [] })
        : json(
            {
              title: 'Service Unavailable',
              status: 503,
              detail: 'Request history is unavailable.'
            },
            503
          ),
    ['read', 'usage']
  );
  const { target, value: component } = mountState(({ target }) => {
    const detail = createQuery(() => ({
      queryKey: ['request', 'retried'],
      queryFn: () => getRequest('request-id'),
      retry: false
    }));
    return mount(RequestTimeline, {
      target,
      props: { detail },
      context: getAllContexts()
    });
  });
  onTestFinished(() => unmount(component));
  await eventually(() =>
    expect(target.querySelector('[role="alert"]')?.textContent).toContain(
      'Request history is unavailable.'
    )
  );

  reachable = true;
  clickButton(target, 'Try again');
  await eventually(() =>
    expect(target.querySelector('p.muted')?.textContent?.trim()).toBe(
      'Response cache: hit'
    )
  );
  expect(target.querySelector('[role="alert"]')).toBeNull();
});

it.each([
  [
    'https://traces.example.test/trace/abc',
    'https://traces.example.test/trace/abc'
  ],
  [undefined, undefined]
])(
  'renders the trace ID with the configured viewer %s',
  async (traceURL, href) => {
    const traceID = '13579bdf02468ace13579bdf02468ace';
    serve(
      () =>
        json({
          id: 'request-id',
          trace_id: traceID,
          trace_url: traceURL,
          attempts: []
        }),
      ['read', 'usage']
    );
    const { target, value: component } = mountState(({ target }) => {
      const detail = createQuery(() => ({
        queryKey: ['trace', traceURL],
        queryFn: () => getRequest('request-id')
      }));
      return mount(RequestTimeline, {
        target,
        props: { detail },
        context: getAllContexts()
      });
    });
    onTestFinished(() => unmount(component));
    await eventually(() => expect(target.textContent).toContain(traceID));
    const link = [...target.querySelectorAll('a')].find(
      (anchor) => anchor.textContent?.trim() === traceID
    );
    expect(link?.getAttribute('href')).toBe(href);
    if (link) expect(link.relList.contains('noreferrer')).toBe(true);
  }
);
