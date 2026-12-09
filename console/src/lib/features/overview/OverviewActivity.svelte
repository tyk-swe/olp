<script lang="ts">
  import Button from '#lib/components/Button.svelte';
  import Callout from '#lib/components/Callout.svelte';
  import EmptyState from '#lib/components/EmptyState.svelte';
  import QueryTable from '#lib/components/QueryTable.svelte';
  import Skeleton from '#lib/components/Skeleton.svelte';
  import { resolve } from '$app/paths';
  import { errorMessage } from '#lib/management/http.js';
  import { formatDate, statusLabel, statusTone } from '#lib/format.js';
  import type { CreateQueryResult } from '@tanstack/svelte-query';
  import type { CursorPage } from '#lib/management/http.js';
  import type { RequestSummary } from '#lib/domain/requests/api.js';
  import { useServiceCapabilities } from '#lib/session/serviceCapabilities.svelte.js';

  const {
    services,
    recentRequests
  }: {
    services: ReturnType<typeof useServiceCapabilities>;
    recentRequests: CreateQueryResult<CursorPage<RequestSummary>>;
  } = $props();
</script>

<section class="section recent-table" aria-labelledby="activity-title">
  <div class="section-heading">
    <div>
      <h2 id="activity-title">Recent requests</h2>
      <p class="section-help">
        Request history keeps operational metadata, never prompts, outputs, tool data or uploaded files.
      </p>
    </div>
    <a class="button button-quiet button-sm" href={resolve('requests')}> Explore requests </a>
  </div>
  {#if services.pending}
    <Skeleton label="Loading recent request metadata…" rows={2} />
  {:else if services.error}
    <Callout tone="danger">
      Request history capabilities are unavailable.
      {#snippet actions()}<Button small onclick={() => services.retry()}>Try again</Button>{/snippet}
    </Callout>
  {:else if !services.limitsEnforced}
    <EmptyState title="Request history is not retained yet">
      This installation does not store request metadata, so recent requests cannot be listed here.
    </EmptyState>
  {:else}
    <QueryTable
      query={recentRequests}
      rows={recentRequests.data?.items}
      key={(request) => request.id}
      label="Five most recent requests"
      loading="Loading recent request metadata…"
      failure={errorMessage(recentRequests.error, 'Recent request metadata is unavailable.')}
      retryLabel="Try again"
      busy={false}
      compact
      emptyTitle="No request metadata yet"
      emptyText="Successful and failed attempts will appear here after a route is active."
      columns={[
        'Started',
        'Route',
        'Operation',
        'Status',
        { label: 'Latency', num: true },
        { label: 'Details', hidden: true }
      ]}
    >
      {#snippet row(request)}
        <td>{formatDate(request.started_at)}</td>
        <td><code>{request.route}</code></td>
        <td>{request.operation} · {request.surface}</td>
        <td>
          <span class="badge {statusTone(request.status_code, request.error_class)}">
            {statusLabel(request.status_code, request.error_class)}
          </span>
        </td>
        <td class="num">{request.total_latency_ms == null ? '—' : `${request.total_latency_ms} ms`}</td>
        <td><a class="table-link" href={resolve(`requests/${request.id}`)}> View timeline </a></td>
      {/snippet}
    </QueryTable>
  {/if}
</section>

<style>
  .recent-table .section-heading {
    display: flex;
    align-items: center;
  }

  .recent-table :global(.scroll-table) {
    margin-top: 0;
  }
</style>
