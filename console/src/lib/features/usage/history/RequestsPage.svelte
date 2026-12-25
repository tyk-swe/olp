<script lang="ts">
  import Button from '#lib/components/Button.svelte';
  import Callout from '#lib/components/Callout.svelte';
  import EmptyState from '#lib/components/EmptyState.svelte';
  import PageTitle from '#lib/shell/branding/PageTitle.svelte';
  import PageHeader from '#lib/components/PageHeader.svelte';
  import Skeleton from '#lib/components/Skeleton.svelte';
  import SavedFilters from '../SavedFilters.svelte';
  import { requestQueries, requestKeys, type RequestPollInterval } from '#lib/domain/requests/api.js';

  import RequestDetailActions from '#lib/features/usage/history/RequestDetailActions.svelte';
  import RequestTimeline from '#lib/features/usage/history/RequestTimeline.svelte';
  import RequestResults from '#lib/features/usage/history/RequestResults.svelte';
  import { goto } from '$app/navigation';
  import { resolve } from '$app/paths';
  import { page } from '$app/state';
  import { UUID } from '#lib/listing/filters.js';
  import { applyListSearch } from '#lib/listing/urlSync.svelte.js';
  import { createQuery } from '@tanstack/svelte-query';
  import { getRequest } from '#lib/features/usage/history/api.js';
  import { useServiceCapabilities } from '#lib/session/serviceCapabilities.svelte.js';

  import {
    requestFilters,
    requestProblem,
    requestSearch,
    requestUrl,
    readRequestForm,
    type RequestListState
  } from '#lib/features/usage/history/requestListState.js';

  let { requestId = '', listState = $bindable() }: { requestId?: string; listState: RequestListState } = $props();

  const services = useServiceCapabilities();
  let validation = $state<string | null>(null);
  let pollInterval = $state<RequestPollInterval>(false);
  const urlForm = $derived(readRequestForm(page.url.searchParams));
  const urlFilters = $derived(requestFilters(urlForm));
  const urlProblem = $derived(requestProblem(urlForm, true));
  $effect(() => {
    void page.url.search;
    validation = null;
  });

  const requests = createQuery(() => {
    const applied = urlFilters;
    const cursor = requestSearch(applied) === requestSearch(listState.applied) ? listState.cursor : undefined;
    return {
      ...requestQueries.page(applied, cursor, pollInterval),
      placeholderData: (previous) => previous,
      enabled: !requestId && !urlProblem && services.limitsEnforced
    };
  });

  const detail = createQuery(() => ({
    queryKey: requestKeys.detail(requestId),
    queryFn: ({ signal }) => getRequest(requestId, signal),
    enabled: Boolean(requestId) && services.limitsEnforced
  }));

  function applyFilters(event: SubmitEvent) {
    event.preventDefault();
    validation = requestProblem(listState, false, listState.applied);
    if (validation) return;
    const lookupId = listState.requestId.trim();
    if (lookupId && UUID.test(lookupId)) {
      const otherFilters = requestFilters({ ...listState, requestId: '' }, listState.applied);
      const search = requestSearch(otherFilters);
      void goto(resolve(`requests/${lookupId}${search ? `?${search}` : ''}`), { reset: false });
      return;
    }
    applyListSearch(listState, requestUrl, requestSearch(requestFilters(listState, listState.applied)));
  }

  function applyStatusClass() {
    validation = requestProblem(listState, false, listState.applied);
    if (validation) return;
    applyListSearch(listState, requestUrl, requestSearch(requestFilters(listState, listState.applied)));
  }

  function resetFilters() {
    validation = null;
    applyListSearch(listState, requestUrl, '');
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
        search={`?${requestSearch(urlFilters)}`}
        apply={(search) => {
          applyListSearch(listState, requestUrl, search.replace(/^\?/, ''));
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
  <RequestResults
    {requests}
    bind:listState
    {applyFilters}
    {resetFilters}
    onStatusClassChange={applyStatusClass}
    {pollInterval}
    onPollChange={(interval) => (pollInterval = interval)}
    problem={validation ?? urlProblem}
    queryProblem={urlProblem}
  />{/if}

<style>
  .service-state {
    margin-top: 1.5rem;
  }
</style>
