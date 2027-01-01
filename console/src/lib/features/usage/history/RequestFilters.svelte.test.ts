import { flushSync, mount, unmount } from 'svelte';
import { describe, expect, it, onTestFinished, vi } from 'vitest';
import { requestQueries } from '#lib/domain/requests/api.js';
import ToolCallsPage from '#lib/features/agents/activity/ToolCallsPage.svelte';
import MediaJobList from '#lib/features/media/MediaJobList.svelte';
import { mediaJobFilters, type MediaJobListState } from '#lib/features/media/mediaJobListState.js';
import { emptyCursorHistory } from '#lib/listing/pagination.js';
import ProviderResourcesPage from '#lib/features/resources/ProviderResourcesPage.svelte';
import UsageFilterForm from '#lib/features/usage/reports/UsageFilterForm.svelte';
import type { UsageDraft } from '#lib/features/usage/reports/usageState.js';
import { OPERATION_KINDS } from '#lib/management/enums.js';
import { json, serve } from '#lib/session/test/transport.js';
import { eventually } from '#test/eventually.js';
import { findControl, mountState, mountWithState, setFieldValue } from '#test/mount.js';
import RequestFacts from './RequestFacts.svelte';
import RequestFilters from './RequestFilters.svelte';
import { requestUrl } from './requestListState.js';
import type { RequestDetail } from './api.js';

const routeId = '00000000-0000-4000-8000-000000000101';
const keyId = '00000000-0000-4000-8000-000000000202';
const providerId = '00000000-0000-4000-8000-000000000303';
const projectId = '00000000-0000-4000-8000-000000000404';

function serveInventories(operations: Parameters<typeof serve>[1], requested: URL[] = []) {
  serve((request) => {
    const url = new URL(request.url);
    requested.push(url);
    const path = url.pathname;
    if (path === '/api/v1/routes') {
      return json({
        items: [
          {
            id: routeId,
            slug: 'support-chat',
            project_id: projectId,
            project_name: 'Customer Support',
            state: 'active',
            latest_revision: { id: 'rev-1', revision: 1, operations: [] }
          }
        ]
      });
    }
    if (path === `/api/v1/api-keys/${keyId}`) {
      return json({ id: keyId, name: 'billing-worker-prod', project_id: projectId, project_name: 'Customer Support' });
    }
    if (path === '/api/v1/api-keys') {
      return json({
        items: [{ id: keyId, name: 'billing-worker-prod', project_id: projectId, project_name: 'Customer Support' }]
      });
    }
    if (path === '/api/v1/providers') {
      return json({ items: [{ id: providerId, name: 'OpenAI Production' }] });
    }
    if (path === '/api/v1/project-memberships') {
      return json({ items: [{ id: projectId, name: 'Customer Support', role: 'manager' }] });
    }
    return json({ items: [] });
  }, operations);
}

describe('RequestFilters', () => {
  it('filters and selects Route, Provider, API key, and Project by name in RequestFilters', async () => {
    serveInventories(['read', 'read_payloads']);
    const listState = $state(requestUrl.state(new URLSearchParams()));
    const onApply = vi.fn((event: SubmitEvent) => event.preventDefault());
    const onReset = vi.fn();
    const onStatusClassChange = vi.fn();

    const { target } = mountWithState(
      RequestFilters,
      { listState, onApply, onReset, onStatusClassChange },
      { attach: true }
    );

    expect(findControl(target, 'Payload search')).toBeTruthy();

    // Open "More filters"
    target.querySelector('summary')?.click();
    flushSync();

    const apiKeyInput = await eventually(() => {
      const found = findControl(target, 'API key');
      expect(found.getAttribute('role')).toBe('combobox');
      expect(found.getAttribute('aria-busy')).toBeNull();
      return found;
    });

    setFieldValue(apiKeyInput, 'billing');
    await eventually(() =>
      expect(target.querySelector('[role="option"]')?.textContent).toContain('billing-worker-prod')
    );

    apiKeyInput.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', bubbles: true, cancelable: true }));
    flushSync();

    expect(listState.apiKeyId).toBe(keyId);
    expect(apiKeyInput.value).toBe('billing-worker-prod');
  });

  it('falls back to manual inputs in RequestFilters when role lacks list permission', async () => {
    serveInventories([]);
    const listState = $state(requestUrl.state(new URLSearchParams()));
    const { target } = mountWithState(
      RequestFilters,
      { listState, onApply: (e: SubmitEvent) => e.preventDefault(), onReset: () => {}, onStatusClassChange: () => {} },
      { attach: true }
    );

    target.querySelector('summary')?.click();
    flushSync();

    await eventually(() => {
      const apiKeyInput = findControl(target, 'API key');
      expect(apiKeyInput.getAttribute('role')).toBeNull();
      expect(apiKeyInput.classList.contains('mono')).toBe(true);
    });
    expect(target.querySelector('[role="alert"]')).toBeNull();
    expect(target.querySelector('input[name="search"]')).toBeNull();
  });

  it('resolves Route and API key names with links in RequestFacts and falls back without permissions', async () => {
    const detail = {
      id: 'req-1',
      route: 'support-chat',
      operation: 'generation',
      surface: 'openai-chat',
      runtime_generation_id: 'gen-1',
      api_key_id: keyId,
      status_code: 200,
      input_tokens: 10,
      cached_input_tokens: 0,
      cache_write_input_tokens: 0,
      output_tokens: 20,
      started_at: '2026-01-01T00:00:00Z',
      completed_at: '2026-01-01T00:00:01Z',
      attempts: []
    } as unknown as RequestDetail;

    const requested: URL[] = [];
    serveInventories(['read'], requested);
    const { target } = mountWithState(RequestFacts, { data: detail }, { attach: true });

    await eventually(() => {
      const routeLink = [...target.querySelectorAll('a')].find((a) => a.textContent?.trim() === 'support-chat');
      const keyLink = [...target.querySelectorAll('a')].find((a) => a.textContent?.trim() === 'billing-worker-prod');
      expect(routeLink?.getAttribute('href')).toContain(`routes/${routeId}`);
      expect(keyLink?.getAttribute('href')).toContain(`keys/${keyId}`);
    });
    expect(requested.some((url) => url.pathname === `/api/v1/api-keys/${keyId}`)).toBe(true);
    expect(requested.some((url) => url.pathname === '/api/v1/api-keys')).toBe(false);
    expect(
      requested.some((url) => url.pathname === '/api/v1/routes' && url.searchParams.get('q') === 'support-chat')
    ).toBe(true);
    expect(requested.every((url) => url.searchParams.get('limit') !== '200')).toBe(true);

    // Fallback without list permissions
    serveInventories([]);
    const fallback = mountWithState(RequestFacts, { data: detail }, { attach: true }).target;
    await eventually(() => expect(fallback.textContent).toContain(keyId));
    expect(
      [...fallback.querySelectorAll('a')].find((a) => a.textContent?.trim() === 'billing-worker-prod')
    ).toBeUndefined();
  });

  it('renders status presets, keeps status_class and status_code mutually clear, and provides structured operation/error controls', async () => {
    const onApply = vi.fn((event: SubmitEvent) => event.preventDefault());
    const onReset = vi.fn();
    const onStatusClassChange = vi.fn();
    const stateRef = $state(requestUrl.state(new URLSearchParams()));

    const { target, value: component } = mountState(({ target }) => {
      return mount(RequestFilters, { target, props: { listState: stateRef, onApply, onReset, onStatusClassChange } });
    });
    onTestFinished(() => unmount(component));

    // Operation select contains all OPERATION_KINDS
    const opSelect = target.querySelector<HTMLSelectElement>('select[name="operation"]');
    expect(opSelect).not.toBeNull();
    const opValues = [...(opSelect?.options ?? [])].map((option) => option.value).filter(Boolean);
    expect(opValues).toEqual([...OPERATION_KINDS]);

    // Cache status select contains all supported cache_result values and binds to listState.cacheResult
    const cacheSelect = target.querySelector<HTMLSelectElement>('select[name="cache_result"]');
    expect(cacheSelect).not.toBeNull();
    const cacheValues = [...(cacheSelect?.options ?? [])].map((option) => option.value).filter(Boolean);
    expect(cacheValues).toEqual(['any_hit', 'hit', 'semantic-hit', 'miss', 'bypass']);
    cacheSelect!.value = 'semantic-hit';
    cacheSelect!.dispatchEvent(new Event('change', { bubbles: true }));
    expect(stateRef.cacheResult).toBe('semantic-hit');

    // Open deferred "More filters" disclosure before inspecting error class input
    const details = target.querySelector<HTMLDetailsElement>('details')!;
    details.open = true;
    details.dispatchEvent(new Event('toggle'));
    flushSync();

    // Error class input has datalist suggestions with readable labels and exact wire values
    const errorInput = target.querySelector<HTMLInputElement>('input[name="error"]');
    expect(errorInput?.getAttribute('list')).toBe('request-error-classes');
    expect(errorInput?.placeholder).toBe('Any error class');
    const errorOptionEls = [...target.querySelectorAll<HTMLOptionElement>('#request-error-classes option')];
    const errorOptions = errorOptionEls.map((option) => option.value);
    expect(errorOptions).toContain('upstream_error');
    expect(errorOptions).toContain('rate_limit_exceeded');
    expect(errorOptionEls.find((option) => option.value === 'invalid_api_key')?.textContent).toBe('Invalid API key');

    // Captured payload select uses plain phrasing while preserving boolean wire values
    const payloadSelect = findControl(target, 'Captured payload', HTMLSelectElement);
    expect([...payloadSelect.options].map((option) => option.textContent?.trim())).toEqual([
      'Any capture state',
      'Captured payload available',
      'No captured payload'
    ]);

    // Selecting a status preset updates statusClass, clears statusCode, and fires onStatusClassChange
    const errorsRadio = target.querySelector<HTMLInputElement>('input[name="status_class"][value="errors"]');
    expect(errorsRadio).not.toBeNull();
    errorsRadio!.checked = true;
    errorsRadio!.dispatchEvent(new Event('change', { bubbles: true }));
    expect(stateRef.statusClass).toBe('errors');
    expect(stateRef.statusCode).toBe('');
    expect(onStatusClassChange).toHaveBeenCalledTimes(1);

    // Typing an exact status code clears statusClass
    const statusInput = target.querySelector<HTMLInputElement>('input[name="status"]');
    expect(statusInput).not.toBeNull();
    statusInput!.value = '429';
    statusInput!.dispatchEvent(new Event('input', { bubbles: true }));
    expect(stateRef.statusCode).toBe('429');
    expect(stateRef.statusClass).toBe('');

    // Clicking "All" preset clears statusCode even when statusClass was already empty
    const allRadio = target.querySelector<HTMLInputElement>('input[name="status_class"][value=""]');
    expect(allRadio?.checked).toBe(false);
    allRadio!.checked = true;
    allRadio!.dispatchEvent(new Event('change', { bubbles: true }));
    expect(stateRef.statusCode).toBe('');
    expect(stateRef.statusClass).toBe('');
    expect(onStatusClassChange).toHaveBeenCalledTimes(2);

    // Request / Trace ID input classifies UUID vs trace ID
    const idInput = target.querySelector<HTMLInputElement>('input[name="id_lookup"]');
    expect(idInput).not.toBeNull();

    const uuid = '123e4567-e89b-12d3-a456-426614174000';
    idInput!.value = uuid;
    idInput!.dispatchEvent(new Event('input', { bubbles: true }));
    expect(stateRef.requestId).toBe(uuid);
    expect(stateRef.traceId).toBe('');

    const traceId = '0123456789abcdef0123456789abcdef';
    idInput!.value = traceId;
    idInput!.dispatchEvent(new Event('input', { bubbles: true }));
    flushSync();
    expect(stateRef.requestId).toBe('');
    expect(stateRef.traceId).toBe(traceId);

    const openTraceLink = [...target.querySelectorAll<HTMLAnchorElement>('a')].find(
      (link) => link.textContent?.trim() === 'Open trace'
    );
    expect(openTraceLink).toBeDefined();
    expect(openTraceLink?.getAttribute('href')).toContain(`traces/${traceId}`);
  });

  it('forwards project_id and active explorer return query on the Open trace link', () => {
    const traceId = '0123456789abcdef0123456789abcdef';
    const stateRef = $state(
      requestUrl.state(new URLSearchParams(`view=traces&project_id=${projectId}&status_class=errors`))
    );
    stateRef.traceId = traceId;

    const { target, value: component } = mountState(({ target }) =>
      mount(RequestFilters, {
        target,
        props: {
          listState: stateRef,
          onApply: (event: SubmitEvent) => event.preventDefault(),
          onReset: () => {},
          onStatusClassChange: () => {}
        }
      })
    );
    onTestFinished(() => unmount(component));

    const openTraceLink = [...target.querySelectorAll<HTMLAnchorElement>('a')].find(
      (link) => link.textContent?.trim() === 'Open trace'
    );
    expect(openTraceLink).toBeDefined();
    const parsed = new URL(openTraceLink!.getAttribute('href')!, 'http://console.test');
    expect(parsed.pathname).toBe(`/traces/${traceId}`);
    expect(parsed.searchParams.get('project_id')).toBe(projectId);
    expect(parsed.searchParams.get('return')).toBe(`view=traces&project_id=${projectId}&status_class=errors`);
  });

  it('shows Session ID in the primary filter bar without opening More filters', () => {
    const stateRef = $state(requestUrl.state(new URLSearchParams('session_id=sess_9f2a4c81')));
    const { target, value: component } = mountState(({ target }) => {
      return mount(RequestFilters, {
        target,
        props: {
          listState: stateRef,
          onApply: (event: SubmitEvent) => event.preventDefault(),
          onReset: () => {},
          onStatusClassChange: () => {}
        }
      });
    });
    onTestFinished(() => unmount(component));

    const details = target.querySelector<HTMLDetailsElement>('details')!;
    expect(details.open).toBe(false);

    const sessionInput = target.querySelector<HTMLInputElement>('input[name="session"]');
    expect(sessionInput).not.toBeNull();
    expect(sessionInput?.closest('details')).toBeNull();
    expect(sessionInput?.value).toBe('sess_9f2a4c81');
  });

  it('pauses polling when a cursor is active and resumes on page one', () => {
    const pageOne = requestQueries.page({ limit: 50 }, undefined, 10_000);
    expect(pageOne.refetchInterval).toBe(10_000);
    expect(pageOne.refetchIntervalInBackground).toBe(false);

    const pageTwo = requestQueries.page({ limit: 50 }, 'cursor-page-2', 10_000);
    expect(pageTwo.refetchInterval).toBe(false);
    expect(pageTwo.refetchIntervalInBackground).toBe(false);

    const disabled = requestQueries.page({ limit: 50 }, undefined, false);
    expect(disabled.refetchInterval).toBe(false);
  });

  it('issues zero picker list requests on mount across filter forms while pickers stay closed', async () => {
    const pickerPaths = new Set([
      '/api/v1/routes',
      '/api/v1/api-keys',
      '/api/v1/providers',
      '/api/v1/project-memberships'
    ]);
    const requested: URL[] = [];
    serveInventories(['read', 'usage', 'configure', 'keys'], requested);

    const reqState = $state(requestUrl.state(new URLSearchParams()));
    mountWithState(
      RequestFilters,
      {
        listState: reqState,
        onApply: (e: SubmitEvent) => e.preventDefault(),
        onReset: () => {},
        onStatusClassChange: () => {}
      },
      { attach: true }
    );

    const usageDraft = $state<UsageDraft>({
      start: '',
      end: '',
      dimension: 'route',
      granularity: 'hour',
      route: '',
      model: '',
      provider_id: '',
      api_key_id: '',
      project_id: '',
      session_id: '',
      operation: '',
      attribution_key: '',
      attribution_value: '',
      attributions: [],
      attribution_match: 'all'
    });
    mountWithState(
      UsageFilterForm,
      { draft: usageDraft, hasNarrowingFilters: false, onApply: () => {}, onReset: () => {} },
      { attach: true }
    );

    const mediaForm = {
      route: '',
      jobState: '',
      lifecycle: '',
      apiKeyId: '',
      providerId: '',
      createdAfter: '',
      createdBefore: ''
    };
    const mediaState = $state<MediaJobListState>({
      ...emptyCursorHistory(),
      ...mediaForm,
      applied: mediaJobFilters(mediaForm)
    });
    mountWithState(
      MediaJobList,
      {
        listState: mediaState,
        problem: null,
        blocked: true,
        query: {
          data: undefined,
          isPending: false,
          isError: false,
          isSuccess: true,
          isFetching: false,
          isPlaceholderData: false,
          error: null,
          refetch: async () => undefined
        } as unknown as Parameters<typeof MediaJobList>[1]['query'],
        onApply: (e: SubmitEvent) => e.preventDefault(),
        onClear: () => {}
      },
      { attach: true }
    );

    mountWithState(ToolCallsPage, {}, { attach: true });

    await new Promise((resolve) => setTimeout(resolve, 50));
    expect(requested.filter((url) => pickerPaths.has(url.pathname))).toEqual([]);

    // ProviderResourcesPage mounts AgentResources (which queries routes with limit=200),
    // while its 3 EntityPickers (route, API key, provider) stay idle with zero picker requests.
    requested.length = 0;
    mountWithState(ProviderResourcesPage, {}, { attach: true });
    await new Promise((resolve) => setTimeout(resolve, 50));
    const providerPagePickerRequests = requested.filter(
      (url) =>
        url.pathname === '/api/v1/api-keys' ||
        url.pathname === '/api/v1/providers' ||
        (url.pathname === '/api/v1/routes' && url.searchParams.get('limit') === '25')
    );
    expect(providerPagePickerRequests).toEqual([]);
  });
});
