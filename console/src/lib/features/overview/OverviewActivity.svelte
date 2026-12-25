<script lang="ts">
  import { resolve } from '$app/paths';
  import type { CreateQueryResult } from '@tanstack/svelte-query';
  import Button from '#lib/components/Button.svelte';
  import Callout from '#lib/components/Callout.svelte';
  import NavIcon from '#lib/components/NavIcon.svelte';
  import QueryTable from '#lib/components/QueryTable.svelte';
  import Skeleton from '#lib/components/Skeleton.svelte';
  import StatusBadge from '#lib/components/StatusBadge.svelte';
  import type { RequestListItem } from '#lib/domain/requests/api.js';
  import { formatDate, formatInteger, stateLabel, stateTitle, statusLabel, statusTone } from '#lib/format.js';
  import { errorMessage, type CursorPage } from '#lib/management/http.js';
  import type { useServiceCapabilities } from '#lib/session/serviceCapabilities.svelte.js';

  const {
    services,
    recentRequests
  }: {
    services: ReturnType<typeof useServiceCapabilities>;
    recentRequests: CreateQueryResult<CursorPage<RequestListItem>>;
  } = $props();
</script>

<section class="section recent-table" aria-labelledby="activity-title">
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
      emptyText="Send a request to the gateway endpoint above to see recent traffic here."
      columns={['Route', 'Operation', 'Status', { label: 'Latency', num: true }, 'Started']}
    >
      {#snippet row(request)}
        <td class="route">
          <a
            class="table-link"
            href={resolve(`requests/${request.id}`)}
            title={request.route}
            aria-label={`View timeline for ${request.route}, ${formatDate(request.started_at)}`}
          >
            <code>{request.route}</code><NavIcon name="arrow" size={14} />
          </a>
        </td>
        <td class="operation">{stateTitle(request.operation)} <span class="muted">· {request.surface}</span></td>
        <td class="status">
          <StatusBadge
            tone={statusTone(request.status_code, request.error_class)}
            label={request.error_class && request.status_code != null
              ? `${request.status_code} ${stateLabel(request.error_class)}`
              : statusLabel(request.status_code, request.error_class)}
          />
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
    max-width: 16rem;
    text-decoration: none;
  }
  .route code {
    min-width: 0;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
    overflow-wrap: normal;
  }
  .route :global(svg) {
    flex: none;
    transform: rotate(-45deg);
    color: var(--foreground-subtle);
  }
  .operation,
  .status,
  .latency,
  .started {
    white-space: nowrap;
  }
  .started {
    color: var(--foreground-muted);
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
  }
  @media (max-width: 40rem) {
    .recent-table :global(.data-table :is(th, td):first-child:not(:only-child)) {
      min-width: min(11rem, 45vw);
    }
    .route a {
      max-width: calc(45vw - 1.75rem);
    }
  }
</style>
