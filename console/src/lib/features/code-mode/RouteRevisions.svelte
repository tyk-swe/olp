<script lang="ts">
  import { createQuery, keepPreviousData } from '@tanstack/svelte-query';
  import CursorPagination from '#lib/components/CursorPagination.svelte';
  import QueryView from '#lib/components/QueryView.svelte';
  import StatusBadge from '#lib/components/StatusBadge.svelte';
  import { formatDate } from '#lib/format.js';
  import { listCodeRevisions } from '#lib/features/code-mode/api.js';
  import {
    cursorPaginationProps,
    emptyCursorHistory
  } from '#lib/listing/pagination.js';
  import { codeKeys } from './codeKeys';
  import { shortId, type CodeDirectory } from './inventory';

  let {
    id,
    directory
  }: {
    id: string;
    directory?: CodeDirectory;
  } = $props();

  const paging = $state(emptyCursorHistory());
  const revisions = createQuery(() => ({
    queryKey: codeKeys.revisions(id, paging.cursor),
    queryFn: ({ signal }) => listCodeRevisions(id, paging.cursor, signal),
    placeholderData: keepPreviousData
  }));
</script>

<section class="revisions" aria-label="Published route revisions">
  <p class="section-help">
    Provider connections are frozen at each publication. Account and API key
    permissions remain live.
  </p>
  <QueryView
    query={revisions}
    loading="Loading revisions…"
    updating={revisions.isPlaceholderData}
  >
    <ul>
      {#each revisions.data?.items ?? [] as revision (revision.id)}
        {@const pool = directory?.pools.get(revision.route.pool_id)}
        <li>
          <div class="rev-head">
            <strong>Revision {revision.route.revision}</strong>
            <StatusBadge
              label={revision.route.enabled ? 'Enabled' : 'Disabled'}
              tone={revision.route.enabled ? 'success' : 'neutral'}
            />
            {#if revision.route.codex_cli_identity}
              <StatusBadge label="Codex identity enabled" tone="warning" />
            {/if}
          </div>
          <p class="muted">
            Published {formatDate(revision.route.published_at)} · Pool
            {pool ? pool.name : shortId(revision.route.pool_id)}
          </p>
          <p class="models">{revision.route.models.join(', ')}</p>
          <code class="rev-id">{revision.id}</code>
        </li>
      {:else}
        <li class="muted">No published revisions yet.</li>
      {/each}
    </ul>
    <CursorPagination
      {...cursorPaginationProps(
        paging,
        revisions.isPlaceholderData ? undefined : revisions.data?.nextCursor
      )}
      label="Revision pages"
    />
  </QueryView>
</section>

<style>
  .revisions {
    display: grid;
    gap: 0.75rem;
  }

  .rev-head {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 0.4rem;
  }

  li {
    display: grid;
    gap: 0.25rem;
    padding: 0.75rem 0;
  }

  li + li {
    border-top: 1px solid var(--border-hairline);
  }

  .models {
    font-size: var(--text-body-sm);
  }

  .muted {
    color: var(--foreground-muted);
    font-size: var(--text-caption);
  }

  .rev-id {
    color: var(--foreground-muted);
    font-size: var(--text-caption);
    overflow-wrap: anywhere;
  }
</style>
