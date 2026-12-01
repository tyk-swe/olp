<script lang="ts">
  import RevisionDiff from './RevisionDiff.svelte';
  import { useAction } from '#lib/editing/action.svelte.js';
  import { readResult } from '#lib/editing/result.js';
  import PageTitle from '#lib/shell/branding/PageTitle.svelte';
  import { confirmAction } from '#lib/components/confirm.js';
  import EmptyState from '#lib/components/EmptyState.svelte';
  import PageHeader from '#lib/components/PageHeader.svelte';
  import QueryView from '#lib/components/QueryView.svelte';
  import ScrollTable from '#lib/components/ScrollTable.svelte';
  import Tabs from '#lib/components/Tabs.svelte';
  import { routeTabs } from './routeTabs.js';
  import { useMutationIntent } from '#lib/editing/mutationIntent.svelte.js';
  import { routeKeys } from '#lib/domain/routes/routeKeys.js';

  import { goto } from '$app/navigation';
  import { resolve } from '$app/paths';
  import { createQuery, useQueryClient } from '@tanstack/svelte-query';
  import { errorMessage as message } from '#lib/management/http.js';
  import {
    diffRouteRevisions,
    getRoute,
    listRouteRevisions,
    restoreRouteRevision,
    type RouteRevision,
    type RouteRevisionDiff
  } from '#lib/features/routes/api.js';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import { fidelityLabel } from '#lib/features/routes/routeFidelity.js';
  import { formatDate, formatInteger, stateTitle } from '#lib/format.js';

  const restoreIntent = useMutationIntent();

  let { routeId }: { routeId: string } = $props();

  const queryClient = useQueryClient();
  const access = useRole();
  const canManage = $derived(access.can('routes.manage'));
  const revisions = createQuery(() => ({
    queryKey: routeKeys.revisions(routeId),
    queryFn: ({ signal }) => listRouteRevisions(routeId, signal)
  }));
  const route = createQuery(() => ({
    queryKey: routeKeys.detail(routeId),
    queryFn: ({ signal }) => getRoute(routeId, signal)
  }));

  const restoreAction = useAction();
  let diffBusy = $state(false);
  const busy = $derived(diffBusy ? 'diff' : restoreAction.key);
  let errorMessage = $state('');
  let fromRevision = $state('');
  let toRevision = $state('');
  let revisionDiff = $state<RouteRevisionDiff | null>(null);

  $effect(() => {
    const items = revisions.data ?? [];
    if (items.length && !toRevision) toRevision = items[0].id;
    if (items.length > 1 && !fromRevision) fromRevision = items[1].id;
  });

  async function compareRevisions() {
    if (!fromRevision || !toRevision || fromRevision === toRevision) {
      errorMessage = 'Choose two different revisions to compare.';
      return;
    }
    diffBusy = true;
    errorMessage = '';
    const result = await readResult(() =>
      diffRouteRevisions(routeId, fromRevision, toRevision)
    );
    diffBusy = false;
    if (result.ok) revisionDiff = result.value;
    else errorMessage = message(result.error);
  }

  async function restore(revision: RouteRevision) {
    if (!canManage) return;
    if (
      !(await confirmAction({
        title: `Restore revision ${revision.revision}?`,
        body: 'It becomes a new draft. The live revision keeps serving traffic until you activate the draft.',
        confirmLabel: 'Restore as draft'
      }))
    )
      return;
    errorMessage = '';
    await restoreAction.run(
      () =>
        restoreIntent.submit(
          { routeId, revisionId: revision.id },
          (input, requestId) =>
            restoreRouteRevision(input.routeId, input.revisionId, requestId)
        ),
      async (restored, current) => {
        const refreshed = await readResult(() =>
          queryClient.invalidateQueries(
            { queryKey: routeKeys.lists },
            { throwOnError: true }
          )
        );
        if (!current()) return;
        if (!refreshed.ok)
          errorMessage = `Draft restored, but refreshing failed. ${message(refreshed.error)}`;
        await goto(resolve(`routes/${restored.id}`));
      },
      {
        key: `restore-${revision.id}`,
        failure: (cause) => message(cause)
      }
    );
    errorMessage = restoreAction.error;
  }
</script>

<PageTitle title="Routes" />

<PageHeader
  title={revisions.data?.[0]?.slug ?? 'Route'}
  description="Restoring an old revision opens it as a new draft. Keys and provider credentials are not rolled back."
  back={{ href: resolve('routes'), label: 'All routes' }}
/>
{#if route.data?.draft_id}
  <Tabs label="Route" tabs={routeTabs(route.data.draft_id, routeId)} />
{/if}
{#if errorMessage}<div class="inline-problem" role="alert">
    {errorMessage}
  </div>{/if}
<QueryView
  query={revisions}
  loading="Loading revision history…"
  emptyWhen={!revisions.data?.length}
>
  {#snippet empty()}
    <EmptyState title="No activated revisions">
      Activate a validated route draft to create revision 1.
    </EmptyState>
  {/snippet}
  <section class="card stack-card" aria-labelledby="compare-heading">
    <h2 id="compare-heading">Compare revisions</h2>
    <div class="compare-fields">
      <div class="form-field">
        <label for="compare-from">From</label><select
          id="compare-from"
          bind:value={fromRevision}
        >
          {#each revisions.data ?? [] as revision (revision.id)}<option
              value={revision.id}
            >
              Revision {revision.revision}
            </option>{/each}
        </select>
      </div>
      <div class="form-field">
        <label for="compare-to">To</label><select
          id="compare-to"
          bind:value={toRevision}
        >
          {#each revisions.data ?? [] as revision (revision.id)}<option
              value={revision.id}
            >
              Revision {revision.revision}
            </option>{/each}
        </select>
      </div>
      <button
        class="button button-secondary"
        type="button"
        onclick={compareRevisions}
        disabled={busy === 'diff'}
        aria-busy={busy === 'diff' || undefined}
      >
        {busy === 'diff' ? 'Comparing…' : 'Compare'}
      </button>
    </div>
  </section>
  {#if revisionDiff}<RevisionDiff diff={revisionDiff} />{/if}
  <div class="revision-table-shell">
    <ScrollTable label="Route revisions">
      <table class="data-table revision-table">
        <thead>
          <tr>
            <th>Revision</th><th>Activated</th><th>Fidelity</th><th>
              Operations
            </th><th>Deadline / attempts</th><th>Targets</th><th>
              <span class="sr-only">Actions</span>
            </th>
          </tr>
        </thead><tbody>
          {#each revisions.data ?? [] as revision (revision.id)}<tr
              id={`revision-${revision.id}`}
            >
              <td data-label="Revision">
                <strong>Revision {revision.revision}</strong><br /><code>
                  {revision.id}
                </code><br /><small>
                  From draft <code>{revision.source_draft_id}</code>
                </small>
                <details>
                  <summary>Routing policy</summary>
                  <pre class="code-block">{JSON.stringify(
                      revision.routing_policy,
                      null,
                      2
                    )}</pre>
                </details>
              </td><td data-label="Activated">
                {formatDate(revision.activated_at)}<br /><small>
                  By {revision.activated_by}
                </small>
              </td><td data-label="Fidelity">
                {fidelityLabel(revision.fidelity, revision.passthrough)}
              </td><td data-label="Operations">
                {revision.operations.map(stateTitle).join(', ')}
              </td><td data-label="Deadline / attempts">
                {formatInteger(revision.overall_timeout_ms)} ms / {revision.max_attempts}
              </td><td data-label="Targets">{revision.targets.length}</td><td
                class="revision-action"
              >
                {#if canManage}<button
                    class="button button-secondary button-sm"
                    type="button"
                    onclick={() => restore(revision)}
                    disabled={Boolean(busy)}
                    aria-busy={busy === `restore-${revision.id}` || undefined}
                  >
                    {busy === `restore-${revision.id}`
                      ? 'Restoring…'
                      : 'Restore as draft'}
                  </button>{/if}
              </td>
            </tr>{/each}
        </tbody>
      </table>
    </ScrollTable>
  </div>
</QueryView>

<style>
  pre {
    max-width: 40rem;
  }
  code {
    font-size: var(--text-control-sm);
    overflow-wrap: anywhere;
  }
  .revision-table small {
    color: var(--foreground-muted);
  }
  .compare-fields {
    display: flex;
    flex-wrap: wrap;
    align-items: end;
    gap: var(--space);
  }
  .compare-fields .form-field {
    flex: 1 1 12rem;
    max-width: 20rem;
  }
  @media (max-width: 40rem) {
    .compare-fields .form-field {
      max-width: none;
    }
    .revision-table-shell :global(.table-shell) {
      overflow: visible;
      border: 0;
      background: transparent;
    }
    .revision-table,
    .revision-table tbody {
      display: grid;
      gap: 0.75rem;
    }
    .revision-table thead {
      position: absolute;
      width: 1px;
      height: 1px;
      overflow: hidden;
      clip: rect(0, 0, 0, 0);
      white-space: nowrap;
    }
    .revision-table tbody tr {
      display: grid;
      grid-template-columns: minmax(0, 1fr) minmax(0, 1fr);
      gap: 0.75rem;
      padding: var(--pad-card);
      border: 1px solid var(--border-hairline);
      border-radius: var(--radius-card);
    }
    .revision-table tbody td {
      display: block;
      min-width: 0;
      min-height: 0;
      padding: 0;
      border: 0;
      overflow-wrap: anywhere;
    }
    .revision-table tbody td::before {
      display: block;
      margin-bottom: 0.2rem;
      content: attr(data-label);
      color: var(--foreground-muted);
      font-size: var(--text-caption);
    }
    .revision-table tbody td:first-child,
    .revision-table tbody .revision-action {
      grid-column: 1 / -1;
    }
    .revision-table tbody .revision-action::before {
      display: none;
    }
    .revision-table tbody .revision-action .button {
      width: 100%;
    }
  }
</style>
