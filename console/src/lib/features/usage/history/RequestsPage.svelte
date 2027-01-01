<script lang="ts">
  import Button from '#lib/components/Button.svelte';
  import Callout from '#lib/components/Callout.svelte';
  import EmptyState from '#lib/components/EmptyState.svelte';
  import PageTitle from '#lib/shell/branding/PageTitle.svelte';
  import PageHeader from '#lib/components/PageHeader.svelte';
  import Skeleton from '#lib/components/Skeleton.svelte';
  import Tabs from '#lib/components/Tabs.svelte';
  import SavedFilters from '../SavedFilters.svelte';
  import { requestQueries, requestKeys, type RequestPollInterval } from '#lib/domain/requests/api.js';

  import RequestDetailActions from '#lib/features/usage/history/RequestDetailActions.svelte';
  import RequestTimeline from '#lib/features/usage/history/RequestTimeline.svelte';
  import RequestResults from '#lib/features/usage/history/RequestResults.svelte';
  import { goto } from '$app/navigation';
  import { resolve } from '$app/paths';
  import { page } from '$app/state';
  import { createQuery } from '@tanstack/svelte-query';
  import { getRequest } from '#lib/features/usage/history/api.js';
  import { useServiceCapabilities } from '#lib/session/serviceCapabilities.svelte.js';

  import {
    apiRequestFilters,
    requestList,
    requestSearch,
    type RequestListState,
    type RequestView
  } from '#lib/features/usage/history/requestListState.js';

  let { requestId = '', listState = $bindable() }: { requestId?: string; listState: RequestListState } = $props();

  const services = useServiceCapabilities();
  const filters = requestList.useFilters(() => listState);
  let pollInterval = $state<RequestPollInterval>(false);

  const activeView = $derived<RequestView>(filters.applied.view ?? 'requests');
  const queryFilters = $derived(apiRequestFilters(filters.applied));

  function tabHref(view: RequestView): string {
    const next = { ...filters.applied, view: view === 'requests' ? undefined : view, from: undefined };
    const search = requestSearch(next);
    return resolve(`requests${search ? `?${search}` : ''}`);
  }

  const viewTabs = $derived([
    { href: tabHref('requests'), label: 'Requests' },
    { href: tabHref('traces'), label: 'Traces' },
    { href: tabHref('sessions'), label: 'Sessions' }
  ]);

  const activeTabHref = $derived(tabHref(activeView));

  const requests = createQuery(() => ({
    ...requestQueries.page(queryFilters, filters.cursor, pollInterval),
    placeholderData: (previous) => previous,
    enabled: !requestId && activeView === 'requests' && !filters.urlProblem && services.limitsEnforced
  }));

  const traces = createQuery(() => ({
    ...requestQueries.tracesPage(queryFilters, filters.cursor, pollInterval),
    placeholderData: (previous) => previous,
    enabled: !requestId && activeView === 'traces' && !filters.urlProblem && services.limitsEnforced
  }));

  const sessions = createQuery(() => ({
    ...requestQueries.sessionsPage(queryFilters, filters.cursor, pollInterval),
    placeholderData: (previous) => previous,
    enabled: !requestId && activeView === 'sessions' && !filters.urlProblem && services.limitsEnforced
  }));

  const detail = createQuery(() => ({
    queryKey: requestKeys.detail(requestId),
    queryFn: ({ signal }) => getRequest(requestId, signal),
    enabled: Boolean(requestId) && services.limitsEnforced
  }));

  function applyFilters(event: SubmitEvent) {
    event.preventDefault();
    const query = filters.validate();
    if (!query) return;
    const { request_id: lookupId, ...other } = query;
    const search = requestSearch(other);
    if (!lookupId) return filters.applySearch(search);
    void goto(resolve(`requests/${lookupId}${search ? `?${search}` : ''}`), { reset: false });
  }

  function resetFilters() {
    filters.reset(activeView === 'requests' ? '' : `view=${activeView}`);
  }

  function clearSession() {
    const next = { ...filters.applied };
    delete next.session_id;
    delete next.from;
    listState.sessionId = '';
    listState.from = '';
    filters.applySearch(requestSearch(next));
  }
</script>

<PageTitle title={requestId ? `Request ${requestId}` : 'Requests'} />

<PageHeader
  title={requestId ? 'Request' : 'Requests'}
  back={requestId ? { href: resolve(`requests${page.url.search}`), label: 'All requests' } : undefined}
>
  {#snippet actions()}
    {#if !requestId}
      <SavedFilters
        scope="history"
        search={`?${requestSearch(filters.applied)}`}
        apply={(search) => {
          filters.applySearch(search.replace(/^\?/, ''));
        }}
      />
    {:else if detail.data}
      <RequestDetailActions data={detail.data} />
    {/if}
  {/snippet}
</PageHeader>

{#if services.pending}<div class="service-state">
    <Skeleton label="Loading request history…" />
  </div>
{:else if services.error}<div class="service-state">
    <Callout tone="danger">
      Request history capabilities are unavailable.
      {#snippet actions()}<Button onclick={() => services.retry()}>Try again</Button>{/snippet}
    </Callout>
  </div>
{:else if !services.limitsEnforced}<div class="service-state">
    <EmptyState title="Request history is not retained">
      Enable limits and accounting enforcement on this installation to record and inspect request timelines.
    </EmptyState>
  </div>
{:else if requestId}
  <RequestTimeline {detail} />
{:else}
  <Tabs tabs={viewTabs} label="Request explorer views" active={activeTabHref} />
  <RequestResults
    view={activeView}
    {requests}
    {traces}
    {sessions}
    bind:listState
    {applyFilters}
    {resetFilters}
    onStatusClassChange={filters.apply}
    onClearSession={clearSession}
    {pollInterval}
    onPollChange={(interval) => (pollInterval = interval)}
    problem={filters.problem}
    queryProblem={filters.urlProblem}
  />{/if}

<style>
  .service-state {
    margin-top: 1.5rem;
  }
</style>
