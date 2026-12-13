<script lang="ts">
  import { resolve } from '$app/paths';
  import type { CreateQueryResult } from '@tanstack/svelte-query';
  import Button from '#lib/components/Button.svelte';
  import Callout from '#lib/components/Callout.svelte';
  import NavIcon from '#lib/components/NavIcon.svelte';
  import QueryTable from '#lib/components/QueryTable.svelte';
  import Skeleton from '#lib/components/Skeleton.svelte';
  import type { RequestSummary } from '#lib/domain/requests/api.js';
  import { formatDate, formatInteger, stateLabel, stateTitle, statusLabel, statusTone } from '#lib/format.js';
  import { errorMessage, type CursorPage } from '#lib/management/http.js';
  import type { useServiceCapabilities } from '#lib/session/serviceCapabilities.svelte.js';

  const {
    services,
    recentRequests
  }: {
    services: ReturnType<typeof useServiceCapabilities>;
    recentRequests: CreateQueryResult<CursorPage<RequestSummary>>;
  } = $props();
</script>

<section class="section recent-table stacked-table" aria-labelledby="activity-title">
  <div class="section-heading">
    <h2 id="activity-title">Recent requests</h2>
    {#if services.limitsEnforced}
      <a class="action-link" href={resolve('requests')}>View all requests <NavIcon name="arrow" size={14} /></a>
    {/if}
  </div>
  {#if services.pending}
    <Skeleton label="Loading request history…" rows={2} />
  {:else if services.error}
    <Callout tone="danger">
      Request history capabilities are unavailable.
      {#snippet actions()}<Button small onclick={() => services.retry()}>Try again</Button>{/snippet}
    </Callout>
  {:else if !services.limitsEnforced}
    <Callout>This installation does not retain request history.</Callout>
  {:else}
    <QueryTable
      query={recentRequests}
      rows={recentRequests.data?.items}
      key={(request) => request.id}
      label="Five most recent requests"
      loading="Loading recent requests…"
      failure={errorMessage(recentRequests.error, 'Recent requests are unavailable.')}
      retryLabel="Try again"
      keepOnRefreshError
      compact
      emptyTitle="No requests yet"
      emptyText="Send a request to an active route to see its timeline here."
      columns={['Route', 'Operation', 'Status', { label: 'Latency', num: true }, 'Started']}
    >
      {#snippet row(request)}
        <td class="route">
          <a
            class="table-link"
            href={resolve(`requests/${request.id}`)}
            aria-label={`View timeline for ${request.route}, ${formatDate(request.started_at)}`}
          >
            <code>{request.route}</code><NavIcon name="arrow" size={14} />
          </a>
        </td>
        <td class="operation">{stateTitle(request.operation)} <span class="muted">· {request.surface}</span></td>
        <td class="status">
          <span class="badge {statusTone(request.status_code, request.error_class)}">
            {#if request.error_class && request.status_code != null}
              {request.status_code} {stateLabel(request.error_class)}
            {:else}
              {statusLabel(request.status_code, request.error_class)}
            {/if}
          </span>
        </td>
        <td class="num latency">
          {request.total_latency_ms == null ? 'N/A' : `${formatInteger(request.total_latency_ms)} ms`}
        </td>
        <td class="started"><time datetime={request.started_at}>{formatDate(request.started_at)}</time></td>
      {/snippet}
    </QueryTable>
  {/if}
</section>

<style>
  .recent-table .section-heading {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 0.25rem 1rem;
  }
  .recent-table :global(.scroll-table) {
    margin-top: 0;
  }
  .route a {
    text-decoration: none;
  }
  .route :global(svg) {
    flex: none;
    transform: rotate(-45deg);
    color: var(--foreground-subtle);
  }
  .started {
    color: var(--foreground-muted);
    white-space: nowrap;
  }
  .status .badge {
    white-space: normal;
    overflow-wrap: anywhere;
  }
  @media (hover: hover) {
    .route a:hover code {
      text-decoration: underline;
      text-underline-offset: 3px;
    }
  }
  @media (max-width: 48rem) {
    .recent-table {
      margin-top: 1.25rem;
    }
    .recent-table :global(tbody tr) {
      grid-template-columns: minmax(0, 1fr) fit-content(45%);
      grid-template-areas: 'route status' 'operation latency' 'started started';
      gap: 0.125rem 0.75rem;
    }
    .route {
      grid-area: route;
    }
    .operation {
      grid-area: operation;
    }
    .status {
      grid-area: status;
      justify-self: end;
    }
    .latency {
      grid-area: latency;
    }
    .started {
      grid-area: started;
      white-space: normal;
    }
  }
</style>
