<script lang="ts">
  import { confirmAction } from '#lib/components/confirm.js';
  import { providerKeys } from '#lib/domain/providers/providerKeys.js';

  import { createQuery, keepPreviousData } from '@tanstack/svelte-query';
  import {
    cursorPaginationProps,
    emptyCursorHistory
  } from '#lib/listing/pagination.js';
  import Callout from '#lib/components/Callout.svelte';
  import CursorPagination from '#lib/components/CursorPagination.svelte';
  import EmptyState from '#lib/components/EmptyState.svelte';
  import QueryView from '#lib/components/QueryView.svelte';
  import {
    listProviderRevisionPage,
    type ProviderRevisionDiff
  } from '#lib/features/providers/revisions.js';
  import { type Provider } from '#lib/domain/providers/api.js';
  import { formatDate } from '#lib/format.js';
  import type { ProviderEditor } from './providerEditor.svelte';
  import ProviderRevisionComparison from './ProviderRevisionComparison.svelte';
  import ProviderRevisionDetail from './ProviderRevisionDetail.svelte';

  let { current, editor }: { current: Provider; editor: ProviderEditor } =
    $props();
  const editorView = $derived(editor.view);
  const busy = $derived(editorView.busy);
  const canManage = $derived(editor.canManage);
  const refreshPending = $derived(editorView.refreshPending);
  const pagination = $state(emptyCursorHistory());
  let viewed = $state<{ id: string; revision: number } | null>(null);
  let revisionFrom = $state('');
  let revisionTo = $state('');
  let revisionDiff = $state<ProviderRevisionDiff | null>(null);
  let comparisonError = $state('');
  const revisions = createQuery(() => ({
    queryKey: providerKeys.revisions(current.id, pagination.cursor),
    queryFn: ({ signal }) =>
      listProviderRevisionPage(current.id, pagination.cursor, signal),
    placeholderData: keepPreviousData
  }));

  $effect(() => {
    const items = revisions.data?.items ?? [];
    if (items.length && !revisionTo) revisionTo = items[0].id;
    if (items.length > 1 && !revisionFrom) revisionFrom = items[1].id;
  });

  async function compare() {
    if (!revisionFrom || !revisionTo || revisionFrom === revisionTo) {
      comparisonError = 'Choose two different revisions to compare.';
      return;
    }
    comparisonError = '';
    const result = await editor.compareRevisions(revisionFrom, revisionTo);
    if (result) revisionDiff = result;
  }

  async function restore(revisionId: string, revision: number) {
    if (!canManage || refreshPending) return;
    if (
      !(await confirmAction({
        title: `Restore revision ${revision}?`,
        body: 'It becomes a new draft. The current credential stays selected and nothing changes until you activate it.',
        confirmLabel: 'Restore as draft'
      }))
    )
      return;
    if (await editor.restoreRevision(revisionId, revision)) revisionDiff = null;
  }

  function resetComparison() {
    revisionFrom = revisionTo = '';
    revisionDiff = null;
  }

  function view(revisionId: string, revision: number) {
    viewed = { id: revisionId, revision };
  }
</script>

<section class="card stack-card" aria-labelledby="provider-revisions-heading">
  <div>
    <h2 id="provider-revisions-heading">Provider revisions</h2>
    <p class="section-help">
      Restoring copies non-secret settings into a new draft and keeps the
      current credential. Old secrets and credential IDs are never shown.
    </p>
  </div>
  {#if refreshPending}<Callout tone="warning">
      The draft was restored. Refresh the view before another restore.
      {#snippet actions()}<button
          type="button"
          class="button button-secondary button-sm"
          disabled={Boolean(busy)}
          onclick={editor.retryRefresh}
        >
          Retry refresh
        </button>{/snippet}
    </Callout>{/if}
  <QueryView
    query={revisions}
    loading="Loading provider revisions…"
    updating={revisions.isPlaceholderData}
    emptyWhen={!revisions.data?.items.length && pagination.history.length === 0}
  >
    {#snippet empty()}<EmptyState title="No activated revision yet">
        Activating this provider creates its first revision.
      </EmptyState>{/snippet}
    {#if (revisions.data?.items.length ?? 0) > 1}<div
        class="revision-compare"
        role="group"
        aria-label="Compare provider revisions"
      >
        <label class="form-field">
          From<select bind:value={revisionFrom}>
            {#each revisions.data?.items ?? [] as item (item.id)}<option
                value={item.id}
              >
                Revision {item.revision}
              </option>{/each}
          </select>
        </label><label class="form-field">
          To<select bind:value={revisionTo}>
            {#each revisions.data?.items ?? [] as item (item.id)}<option
                value={item.id}
              >
                Revision {item.revision}
              </option>{/each}
          </select>
        </label><button
          class="button button-secondary"
          type="button"
          onclick={compare}
          aria-busy={busy === 'revision-diff'}
          disabled={Boolean(busy)}
        >
          {busy === 'revision-diff' ? 'Comparing…' : 'Compare'}
        </button>
      </div>{/if}
    {#if comparisonError}<p class="field-error" role="alert">
        {comparisonError}
      </p>{/if}
    <ProviderRevisionComparison {revisionDiff} />
    <div aria-busy={revisions.isPlaceholderData}>
      {#each revisions.data?.items ?? [] as item (item.id)}<article
          class="revision-row"
        >
          <div>
            <strong>Revision {item.revision}</strong><small>
              Activated {formatDate(item.activated_at)} by
              <code>{item.activated_by}</code>
            </small><small>
              {item.model_count} models, {item.historical_credential_version ==
              null
                ? 'workload identity'
                : `credential version ${item.historical_credential_version}`}
            </small>
          </div>
          <div class="revision-actions">
            <button
              class="button button-quiet button-sm"
              type="button"
              aria-label={`View revision ${item.revision}`}
              onclick={() => view(item.id, item.revision)}
            >
              View
            </button>
            {#if canManage}<button
                class="button button-secondary button-sm"
                type="button"
                onclick={() => restore(item.id, item.revision)}
                disabled={Boolean(busy) ||
                  refreshPending ||
                  revisions.isPlaceholderData}
              >
                {busy === 'revision-restore'
                  ? 'Restoring…'
                  : 'Restore as draft'}
              </button>{/if}
          </div>
        </article>{/each}
    </div>
    <CursorPagination
      {...cursorPaginationProps(
        pagination,
        revisions.isPlaceholderData ? null : revisions.data?.nextCursor,
        resetComparison
      )}
      label="Provider revision pages"
    />
  </QueryView>
</section>

{#if viewed}
  {#key viewed.id}<ProviderRevisionDetail
      providerId={current.id}
      {viewed}
      spec={editor.providerSpec}
      onClose={() => (viewed = null)}
    />{/key}
{/if}

<style>
  .revision-compare {
    display: flex;
    flex-wrap: wrap;
    align-items: end;
    gap: var(--space-tight) var(--space);
  }
  .revision-compare .form-field {
    min-width: 10rem;
  }
  .revision-row {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    justify-content: space-between;
    gap: var(--space);
    padding-block: 0.75rem;
    border-top: 1px solid var(--border-hairline);
  }
  .revision-row > div:first-child {
    display: grid;
    min-width: 0;
    gap: 0.2rem;
  }
  .revision-actions {
    display: flex;
    flex-wrap: wrap;
    gap: var(--space-tight);
  }
  small {
    color: var(--foreground-muted);
    overflow-wrap: anywhere;
  }
  code {
    font-size: var(--text-caption);
  }
</style>
