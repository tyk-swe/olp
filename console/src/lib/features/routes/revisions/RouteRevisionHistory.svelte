<script lang="ts">
  import RevisionDiff from './RevisionDiff.svelte';
  import { useAction, useMutation } from '#lib/editing/action.svelte.js';
  import { formProblem } from '#lib/editing/validation.js';
  import PageTitle from '#lib/shell/branding/PageTitle.svelte';
  import Button from '#lib/components/Button.svelte';
  import CodeBlock from '#lib/components/CodeBlock.svelte';
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import EmptyState from '#lib/components/EmptyState.svelte';
  import PageHeader from '#lib/components/PageHeader.svelte';
  import QueryTable from '#lib/components/QueryTable.svelte';
  import QueryView from '#lib/components/QueryView.svelte';
  import Tabs from '#lib/components/Tabs.svelte';
  import { routeTabs } from '#lib/features/routes/routeTabs.js';
  import { routeKeys } from '#lib/domain/routes/api.js';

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
  } from './revisionApi.js';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import { fidelityLabel } from '#lib/features/routes/drafts/routeFidelity.js';
  import { formatDate, formatInteger, stateTitle } from '#lib/format.js';

  let { routeId }: { routeId: string } = $props();

  const queryClient = useQueryClient();
  const access = useRole();
  const canManage = $derived(access.allows('POST /api/v1/route-drafts'));
  const revisions = createQuery(() => ({
    queryKey: routeKeys.revisions(routeId),
    queryFn: ({ signal }) => listRouteRevisions(routeId, signal)
  }));
  const route = createQuery(() => ({
    queryKey: routeKeys.detail(routeId),
    queryFn: ({ signal }) => getRoute(routeId, signal)
  }));

  const restoreMutation = useMutation();
  const diffAction = useAction();
  const busy = $derived(diffAction.busy ? 'diff' : restoreMutation.key);
  const errorMessage = $derived(restoreMutation.error || diffAction.error);
  let fromRevision = $state('');
  let toRevision = $state('');
  let revisionDiff = $state<RouteRevisionDiff | null>(null);

  $effect(() => {
    const items = revisions.data ?? [];
    if (items.length && !toRevision) toRevision = items[0].id;
    if (items.length > 1 && !fromRevision) fromRevision = items[1].id;
  });

  async function compareRevisions() {
    restoreMutation.dismiss();
    if (!fromRevision || !toRevision || fromRevision === toRevision) {
      diffAction.check(formProblem('Choose two different revisions to compare.'));
      return;
    }
    await diffAction.run(
      () => diffRouteRevisions(routeId, fromRevision, toRevision),
      (diff) => {
        revisionDiff = diff;
      },
      { key: 'diff', failure: (cause) => message(cause) }
    );
  }

  async function restore(revision: RouteRevision) {
    if (!canManage) return;
    diffAction.dismiss();
    await restoreMutation.submit(
      { routeId, revisionId: revision.id },
      (input, requestId) => restoreRouteRevision(input.routeId, input.revisionId, requestId),
      async (restored) => {
        await queryClient.invalidateQueries({ queryKey: routeKeys.lists }, { throwOnError: true });
        await goto(resolve(`routes/${restored.id}?draft=1`));
      },
      {
        key: `restore-${revision.id}`,
        failure: (cause, stage) =>
          stage === 'accept' ? `Draft restored, but refreshing failed. ${message(cause)}` : message(cause)
      }
    );
  }
</script>

<PageTitle title="Routes" />

<PageHeader title={revisions.data?.[0]?.slug ?? 'Route'} back={{ href: resolve('routes'), label: 'All routes' }} />
{#if route.data?.draft_id}
  <Tabs label="Route" tabs={routeTabs(route.data.draft_id, routeId)} />
{/if}
<FormErrorSummary message={errorMessage} />
<QueryView query={revisions} loading="Loading revision history…" emptyWhen={!revisions.data?.length}>
  {#snippet empty()}
    <EmptyState title="No activated revisions">
      Activate a route draft to create the first revision in this history.
    </EmptyState>
  {/snippet}
  <section class="card stack-card" aria-labelledby="compare-heading">
    <h2 id="compare-heading">Compare revisions</h2>
    <div class="compare-fields">
      <SelectField
        label="From"
        bind:value={fromRevision}
        options={(revisions.data ?? []).map((revision) => ({
          value: revision.id,
          label: `Revision ${revision.revision}`
        }))}
      />
      <SelectField
        label="To"
        bind:value={toRevision}
        options={(revisions.data ?? []).map((revision) => ({
          value: revision.id,
          label: `Revision ${revision.revision}`
        }))}
      />
      <Button busy={busy === 'diff'} onclick={compareRevisions}>
        {busy === 'diff' ? 'Comparing…' : 'Compare'}
      </Button>
    </div>
  </section>
  {#if revisionDiff}<RevisionDiff diff={revisionDiff} />{/if}
  <div class="revision-table-shell">
    <QueryTable
      emptyText="Publish this route to record a revision."
      rows={revisions.data}
      key={(revision) => revision.id}
      rowId={(revision) => `revision-${revision.id}`}
      label="Route revisions"
      tableClass="revision-table"
      columns={[
        'Revision',
        'Activated',
        'Fidelity',
        'Operations',
        'Deadline / attempts',
        'Targets',
        { label: 'Actions', hidden: true }
      ]}
    >
      {#snippet row(revision)}
        <td data-label="Revision">
          <strong>Revision {revision.revision}</strong><br /><code>
            {revision.id}
          </code><br /><small>
            From draft <code>{revision.source_draft_id}</code>
          </small>
          <details>
            <summary>Routing policy</summary>
            <CodeBlock label={`Routing policy for revision ${revision.revision}`}>
              {JSON.stringify(revision.routing_policy, null, 2)}
            </CodeBlock>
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
        </td><td data-label="Targets">{revision.targets.length}</td><td class="revision-action">
          {#if canManage}<Button
              small
              busy={busy === `restore-${revision.id}`}
              srContext={`revision ${revision.revision}`}
              onclick={() => restore(revision)}
              disabled={Boolean(busy)}
            >
              {busy === `restore-${revision.id}` ? 'Restoring…' : 'Restore as draft'}
            </Button>{/if}
        </td>
      {/snippet}
    </QueryTable>
  </div>
</QueryView>

<style>
  .revision-table-shell :global(.revision-table .code-block) {
    max-width: 40rem;
  }
  code {
    font-size: var(--text-control-sm);
    overflow-wrap: anywhere;
  }
  .revision-table-shell :global(.revision-table small) {
    color: var(--foreground-muted);
  }
  .compare-fields {
    display: flex;
    flex-wrap: wrap;
    align-items: end;
    gap: var(--space);
  }
  .compare-fields :global(.form-field) {
    flex: 1 1 12rem;
    max-width: 20rem;
  }
  @media (max-width: 40rem) {
    .compare-fields :global(.form-field) {
      max-width: none;
    }
  }
</style>
