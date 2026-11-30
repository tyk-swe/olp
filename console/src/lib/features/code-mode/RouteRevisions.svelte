<script lang="ts">
  import { createQuery, keepPreviousData } from '@tanstack/svelte-query';
  import { listCodeRevisions } from '#lib/features/code-mode/api.js';
  import {
    emptyCursorHistory,
    cursorPaginationProps
  } from '#lib/listing/pagination.js';
  import CursorPagination from '#lib/components/CursorPagination.svelte';
  import QueryView from '#lib/components/QueryView.svelte';
  import { formatDate } from '#lib/format.js';
  import { codeKeys } from './codeKeys';
  let { id }: { id: string } = $props();
  const paging = $state(emptyCursorHistory());
  const revisions = createQuery(() => ({
    queryKey: codeKeys.revisions(id, paging.cursor),
    queryFn: ({ signal }) => listCodeRevisions(id, paging.cursor, signal),
    placeholderData: keepPreviousData
  }));
</script>

<section aria-label="Published route revisions">
  <h3>Published route revisions</h3>
  <p class="section-help">
    Provider connections are frozen at publication. Connection edits require a
    new publication, while account and key permissions remain live.
  </p>
  <QueryView
    query={revisions}
    loading="Loading revisions…"
    updating={revisions.isPlaceholderData}
  >
    <ul>
      {#each revisions.data?.items ?? [] as revision (revision.id)}<li>
          <strong>Revision {revision.route.revision}</strong> · {formatDate(
            revision.route.published_at
          )} · {revision.route.enabled ? 'Enabled' : 'Disabled'}
          <p class="section-help">
            Pool {revision.route.pool_id} · {revision.route.models.join(', ')}
          </p>
          <p class="section-help">
            Codex CLI identity compatibility {revision.route.codex_cli_identity
              ? 'enabled. Native Codex subscription requests use the Codex compatibility profile, which normalizes client identity headers and recognized request structure. This may violate provider terms and risk account suspension.'
              : 'disabled for native traffic. Codex translation policies can still apply Codex compatibility shaping.'}
          </p>
          <code>{revision.id}</code>
        </li>{:else}<li class="section-help">No published revisions.</li>{/each}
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
  section {
    display: grid;
    gap: var(--space-tight);
    padding-top: var(--space);
    border-top: 1px solid var(--border-hairline);
  }
  h3,
  strong {
    font-weight: 600;
  }
  li {
    padding: 0.75rem 0;
  }
  li + li {
    border-top: 1px solid var(--border-hairline);
  }
  code {
    overflow-wrap: anywhere;
  }
</style>
