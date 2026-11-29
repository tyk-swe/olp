<script lang="ts">
  import { resolve } from '$app/paths';
  import { page } from '$app/state';
  import { formatDate, stateTitle, statusLabel } from '#lib/format.js';
  import { timeOrder } from '#lib/listing/filters.js';
  import type { RequestSummary } from '#lib/domain/requests/api.js';

  let { items, sessionId }: { items: RequestSummary[]; sessionId: string } =
    $props();

  const sessionItems = $derived(
    [...items].sort((a, b) =>
      timeOrder(a.started_at) < timeOrder(b.started_at)
        ? -1
        : timeOrder(a.started_at) > timeOrder(b.started_at)
          ? 1
          : a.id < b.id
            ? -1
            : 1
    )
  );
</script>

<section class="card session-card" aria-labelledby="session-heading">
  <h2 id="session-heading">
    Session timeline <small class="mono">{sessionId}</small>
  </h2>
  <p class="section-help">
    Shows this page of requests, oldest first. Use the page controls to see
    earlier or later requests.
  </p>
  {#if sessionItems.length}
    <ol class="session-list">
      {#each sessionItems as request (request.id)}
        <li>
          <time datetime={request.started_at}>
            {formatDate(request.started_at)}
          </time>
          <span>
            {request.route} · {stateTitle(request.operation)} · {statusLabel(
              request.status_code,
              request.error_class
            )}
          </span>
          <a
            class="table-link"
            href={resolve(`requests/${request.id}${page.url.search}`)}
          >
            View
          </a>
        </li>
      {/each}
    </ol>
  {:else}
    <p class="section-help">No requests on this page.</p>
  {/if}
</section>

<style>
  .session-card {
    display: grid;
    gap: 0.75rem;
    margin-top: var(--space);
    padding: var(--pad-card);
  }
  .session-list {
    color: var(--foreground-muted);
    font-size: var(--text-body-sm);
  }
  .session-list li {
    display: flex;
    flex-wrap: wrap;
    min-width: 0;
    gap: 0.75rem;
    align-items: baseline;
    padding: 0.15rem 0;
    overflow-wrap: anywhere;
  }
  .session-card small {
    overflow-wrap: anywhere;
  }
</style>
