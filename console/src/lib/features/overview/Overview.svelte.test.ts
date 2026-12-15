import { flushSync } from 'svelte';
import { expect, it, onTestFinished, vi } from 'vitest';
import { usageCompleteness } from '#lib/features/usage/test/fixtures.js';
import { problem, routes, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { clickButton, findButton, mountWithState } from '#test/mount.js';
import Overview from './Overview.svelte';

vi.mock('$app/state', () => ({ page: { url: new URL('http://console.test/') } }));

const capabilities = { local_login_enabled: true, oidc_login_enabled: false, limits_enforced: true };
const configured = { active_providers: 2, enabled_models: 7, active_routes: 3, usable_api_key: true };
const fresh = { active_providers: 0, enabled_models: 0, active_routes: 0, usable_api_key: false };
const request = {
  id: 'first',
  started_at: '2026-01-01T12:00:00Z',
  surface: 'native',
  operation: 'generation',
  route: 'assistant',
  status_code: 502,
  error_class: 'timeout',
  total_latency_ms: 810
};

it('takes a new owner directly to the first unfinished setup step and skips empty reports', async () => {
  const report = vi.fn();
  serve(
    routes({
      '/api/v1/auth/capabilities': capabilities,
      '/api/v1/overview': fresh,
      '/api/v1/requests': { items: [] },
      '/api/v1/usage/*': report
    }),
    ['read', 'usage', 'configure']
  );
  const { target } = mountWithState(Overview);
  await eventually(() =>
    expect(target.querySelector('a[aria-current="step"]')?.getAttribute('href')).toBe('/providers/new')
  );
  expect(target.textContent).toContain('0 of 3 complete');
  expect(report).not.toHaveBeenCalled();
});

it.each([
  [0, '/providers/new'],
  [1, '/routes/new']
] as const)('chooses the next step with an active provider and %i enabled models', async (enabled_models, href) => {
  serve(
    routes({
      '/api/v1/auth/capabilities': capabilities,
      '/api/v1/overview': { ...fresh, active_providers: 1, enabled_models },
      '/api/v1/requests': { items: [] }
    }),
    ['read', 'configure']
  );
  const { target } = mountWithState(Overview);
  await eventually(() => expect(target.querySelector('a[aria-current="step"]')?.getAttribute('href')).toBe(href));
});

it('offers viewers the configuration they can read without fetching restricted traffic', async () => {
  const restricted = vi.fn();
  serve(
    routes({
      '/api/v1/auth/capabilities': capabilities,
      '/api/v1/overview': fresh,
      '/api/v1/requests': restricted,
      '/api/v1/usage/*': restricted
    }),
    ['read']
  );
  const { target } = mountWithState(Overview);
  await eventually(() => expect(target.textContent).toContain('Ask an owner or operator'));
  expect(target.querySelector('a[aria-current="step"]')?.getAttribute('href')).toBe('/providers');
  expect(target.querySelector('a[href$="/new"],a[href="/playground"]')).toBeNull();
  clickButton(target, 'Refresh');
  await eventually(() => expect(findButton(target, 'Refresh')?.disabled).toBe(false));
  expect(restricted).not.toHaveBeenCalled();
});

it('keeps the next permitted action available when request history is disabled', async () => {
  const history = vi.fn();
  serve(
    routes({
      '/api/v1/auth/capabilities': { ...capabilities, limits_enforced: false },
      '/api/v1/overview': { ...configured, usable_api_key: false },
      '/api/v1/requests': history,
      '/api/v1/usage/*': history
    }),
    ['read', 'usage', 'keys']
  );
  const { target } = mountWithState(Overview);
  await eventually(() => expect(target.textContent).toContain('does not retain request history'));
  expect(target.querySelector('a[href="/keys/new"]')?.textContent).toContain('Create an API key');
  expect(history).not.toHaveBeenCalled();
});

it('opens the same rolling report it plots, including sparse and partial hours, alongside request timelines', async () => {
  vi.useFakeTimers({ toFake: ['Date'] });
  onTestFinished(() => {
    vi.useRealTimers();
  });
  const now = new Date('2026-01-02T12:30:00Z');
  const later = new Date(now.getTime() + 86_400_000);
  vi.setSystemTime(now);
  const summary = vi
    .fn<(request: Request) => ReturnType<typeof usageCompleteness>>()
    .mockReturnValueOnce(usageCompleteness({ request_count: 1234, unpriced_count: 1 }))
    .mockReturnValue(usageCompleteness({ request_count: 0 }));
  const series = vi.fn((req: Request) => ({
    items:
      Date.parse(new URL(req.url).searchParams.get('end')!) < later.valueOf()
        ? [
            { bucket: '2026-01-01T12:00:00Z', request_count: 10 },
            { bucket: '2026-01-02T12:00:00Z', request_count: 1224 }
          ]
        : []
  }));
  serve(
    routes({
      '/api/v1/auth/capabilities': capabilities,
      '/api/v1/overview': configured,
      '/api/v1/requests': { items: [request] },
      '/api/v1/usage/summary': summary,
      '/api/v1/usage/time-series': series
    }),
    ['read', 'usage']
  );
  const { target } = mountWithState(Overview);
  const report = () => target.querySelector<HTMLAnchorElement>('a[href^="/usage?"]');
  await eventually(() => expect(report()).toBeTruthy());
  const period = new URL(report()!.href).searchParams;
  const start = Date.parse(period.get('start')!);
  const end = Date.parse(period.get('end')!);
  expect(end - start).toBe(86_400_000);
  for (const url of [summary.mock.calls[0][0].url, series.mock.calls[0][0].url]) {
    const params = new URL(url).searchParams;
    expect(params.get('start')).toBe(period.get('start'));
    expect(params.get('end')).toBe(period.get('end'));
  }
  expect(target.textContent).toContain('1,234');
  expect(target.textContent).toContain('Some traffic is unpriced');
  expect(target.querySelector('a[href="/requests/first"]')?.textContent).toContain(request.route);
  expect(target.textContent).toContain('810 ms');
  expect(target.textContent).toContain('timeout');
  const scrubber = target.querySelector<HTMLInputElement>('input[type="range"]')!;
  const inspect = (key: string) => {
    scrubber.dispatchEvent(new KeyboardEvent('keydown', { key, bubbles: true }));
    flushSync();
    return scrubber.getAttribute('aria-valuetext');
  };
  expect(inspect('Home')).toContain('10 requests');
  expect(inspect('ArrowRight')).toContain('No records');
  expect(inspect('End')).toContain('1,224 requests');
  vi.setSystemTime(later);
  clickButton(target, 'Refresh');
  await eventually(() => expect(target.textContent).toContain('No hourly activity'));
  expect(Date.parse(new URL(report()!.href).searchParams.get('end')!)).toBeGreaterThanOrEqual(later.valueOf());
});

it('retains the previous report on a failed refresh and retries without losing recent requests', async () => {
  const summary = vi
    .fn()
    .mockReturnValueOnce(usageCompleteness({ request_count: 1234 }))
    .mockReturnValueOnce(problem(503, 'Unavailable'))
    .mockReturnValue(usageCompleteness({ request_count: 2345 }));
  serve(
    routes({
      '/api/v1/auth/capabilities': capabilities,
      '/api/v1/overview': configured,
      '/api/v1/requests': { items: [request] },
      '/api/v1/usage/summary': summary,
      '/api/v1/usage/time-series': { items: [] }
    }),
    ['read', 'usage']
  );
  const { target } = mountWithState(Overview, {});
  await eventually(() => expect(target.textContent).toContain('1,234'));
  clickButton(target, 'Refresh');
  await eventually(() => expect(target.textContent).toContain('Request traffic is unavailable'));
  expect(target.textContent).toContain('1,234');
  expect(target.textContent).toContain(request.route);
  clickButton(target, 'Retry');
  await eventually(() => expect(target.textContent).toContain('2,345'));
});
