<script lang="ts">
  import Callout from '#lib/components/Callout.svelte';
  import EmptyState from '#lib/components/EmptyState.svelte';
  import QueryView from '#lib/components/QueryView.svelte';
  import ScrollTable from '#lib/components/ScrollTable.svelte';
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
        Request history keeps operational metadata, never prompts, outputs, tool
        data or uploaded files.
      </p>
    </div>
    <a class="button button-quiet button-sm" href={resolve('requests')}>
      Explore requests
    </a>
  </div>
  {#if services.pending}
    <Skeleton label="Loading recent request metadata…" rows={2} />
  {:else if services.error}
    <Callout tone="danger">
      Request history capabilities are unavailable.
      {#snippet actions()}<button
          class="button button-secondary button-sm"
          type="button"
          onclick={() => services.retry()}
        >
          Try again
        </button>{/snippet}
    </Callout>
  {:else if !services.retentionEnforced}
    <EmptyState title="Request history is not retained yet">
      This installation does not store request metadata, so recent requests
      cannot be listed here.
    </EmptyState>
  {:else}
    <QueryView
      query={recentRequests}
      compact
      loading="Loading recent request metadata…"
      failure={errorMessage(
        recentRequests.error,
        'Recent request metadata is unavailable.'
      )}
      retryLabel="Try again"
      emptyWhen={!recentRequests.data?.items.length}
    >
      {#snippet empty()}
        <EmptyState title="No request metadata yet">
          Successful and failed attempts will appear here after a route is
          active.
        </EmptyState>
      {/snippet}
      <ScrollTable label="Five most recent requests">
        <table class="data-table">
          <thead>
            <tr>
              <th>Started</th><th>Route</th><th>Operation</th><th>
                Status
              </th><th class="num">Latency</th><th>
                <span class="sr-only">Details</span>
              </th>
            </tr>
          </thead>
          <tbody>
            {#each recentRequests.data?.items ?? [] as request (request.id)}
              <tr>
                <td>{formatDate(request.started_at)}</td>
                <td><code>{request.route}</code></td>
                <td>{request.operation} · {request.surface}</td>

                <td>
                  <span
                    class="badge {statusTone(
                      request.status_code,
                      request.error_class
                    )}"
                  >
                    {statusLabel(request.status_code, request.error_class)}
                  </span>
                </td>

                <td class="num">
                  {request.total_latency_ms == null
                    ? '—'
                    : `${request.total_latency_ms} ms`}
                </td>

                <td>
                  <a
                    class="table-link"
                    href={resolve(`requests/${request.id}`)}
                  >
                    View timeline
                  </a>
                </td>
              </tr>
            {/each}
          </tbody>
        </table>
      </ScrollTable>
    </QueryView>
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
