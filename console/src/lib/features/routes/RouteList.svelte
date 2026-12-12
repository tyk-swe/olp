<script lang="ts">
  import Button from '#lib/components/Button.svelte';
  import EmptyState from '#lib/components/EmptyState.svelte';
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import PageTitle from '#lib/shell/branding/PageTitle.svelte';
  import QueryTable from '#lib/components/QueryTable.svelte';
  import Skeleton from '#lib/components/Skeleton.svelte';
  import { confirmAction } from '#lib/components/confirm.js';
  import { useMutation } from '#lib/editing/action.svelte.js';

  import { routeKeys } from '#lib/domain/routes/routeKeys.js';
  import { retiringTargets } from '#lib/features/routes/drafts/routeTargetModel.js';

  import { resolve } from '$app/paths';
  import { createQuery, keepPreviousData, useQueryClient } from '@tanstack/svelte-query';
  import { errorMessage } from '#lib/management/http.js';
  import ReadOnlyNote from '#lib/components/ReadOnlyNote.svelte';
  import { listRouteDraftPage, retireRoute } from '#lib/features/routes/api.js';
  import { listRoutePage, type ActiveRoute } from '#lib/domain/routes/api.js';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import { formatDate, formatInteger, stateTitle } from '#lib/format.js';
  import type { RouteListState } from '#lib/features/routes/routeListState.js';

  let { listState = $bindable() }: { listState: RouteListState } = $props();
  const access = useRole();
  const canManage = $derived(access.allows('POST /api/v1/route-drafts'));
  const queryClient = useQueryClient();
  const retireMutation = useMutation();
  const retiring = $derived(retireMutation.key || null);

  const drafts = createQuery(() => {
    const cursor = listState.draft.cursor;
    return {
      queryKey: routeKeys.draftPage(cursor),
      queryFn: ({ signal }) => listRouteDraftPage(cursor, signal),
      placeholderData: keepPreviousData
    };
  });
  const activeRoutes = createQuery(() => {
    const cursor = listState.route.cursor;
    return {
      queryKey: routeKeys.page(cursor),
      queryFn: ({ signal }) => listRoutePage(cursor, signal),
      placeholderData: keepPreviousData
    };
  });

  const nothingYet = $derived(
    [drafts, activeRoutes].every((query) => query.isSuccess && !query.data.items.length) &&
      !listState.draft.history.length &&
      !listState.route.history.length
  );

  async function retire(item: ActiveRoute) {
    if (retiring !== null) return;
    if (
      !(await confirmAction({
        title: `Retire ${item.slug}?`,
        body: 'Clients calling this route get errors until you restore and activate a revision.',
        confirmLabel: 'Retire route',
        danger: true
      }))
    )
      return;
    await retireMutation.submit(
      [item.id, item.etag] as const,
      (input, requestId) => retireRoute(...input, requestId),
      async () => {
        await queryClient.invalidateQueries({ queryKey: routeKeys.lists });
      },
      { key: item.id, failure: (error) => `${item.slug}: ${errorMessage(error)}` }
    );
  }
</script>

<PageTitle title="Routes" />

{#if canManage && !nothingYet}
  <div class="toolbar">
    <div class="page-actions"><a class="button button-primary" href={resolve('routes/new')}>New route draft</a></div>
  </div>
{/if}
{#if !canManage}<ReadOnlyNote>Your role can view routes but not create, edit, or activate them.</ReadOnlyNote>{/if}
{#if drafts.isPending && activeRoutes.isPending}
  <Skeleton label="Loading routes and drafts…" />
{:else if nothingYet}
  <EmptyState title="No routes yet">
    Enable a provider model, then build and simulate a public route slug.
    {#snippet action()}
      {#if canManage}<a class="button button-primary" href={resolve('routes/new')}>Build first route</a>{/if}
    {/snippet}
  </EmptyState>
{:else}
  <section class="section route-section" aria-labelledby="published-routes-heading">
    <h2 id="published-routes-heading">Published routes</h2>
    {#if retireMutation.error}<div class="retire-error"><FormErrorSummary message={retireMutation.error} /></div>{/if}
    <QueryTable
      query={activeRoutes}
      rows={activeRoutes.data?.items}
      key={(item) => item.id}
      label="Published routes table"
      loading="Loading published routes…"
      columns={[
        'Public slug',
        'Status',
        'Latest revision',
        'Operations',
        'Targets',
        'Activated',
        'Created by',
        { label: 'Actions', hidden: true }
      ]}
      emptyTitle="No published routes on this page"
      busy={activeRoutes.isPlaceholderData}
      compact
      emptyWhen={!activeRoutes.data?.items.length}
      pages={{ state: listState.route, next: activeRoutes.data?.nextCursor, label: 'Published route pages' }}
    >
      {#snippet row(item)}
        {@const retiringCount = retiringTargets(item.latest_revision.targets)}
        <td>
          <strong><code>{item.slug}</code></strong><br />
          <small>{item.project_name ?? 'Installation-wide'}</small>
        </td>
        <td><span class="badge" class:success={item.state === 'active'}>{stateTitle(item.state)}</span></td>
        <td>
          Revision {item.latest_revision.revision}<br />
          <small>{item.revision_count} total</small>
        </td>
        <td>{item.latest_revision.operations.map(stateTitle).join(', ')}</td>
        <td>
          {item.latest_revision.targets.length}{#if retiringCount}<br /><span class="badge warning">
              {retiringCount} retiring
            </span>{/if}
        </td>
        <td>{formatDate(item.latest_revision.activated_at)}</td>
        <td>{item.created_by_email ?? 'A removed account'}</td>
        <td>
          <div class="row-actions">
            <a class="button button-secondary button-sm" href={resolve(`routes/${item.id}/revisions`)}>
              History & restore
            </a>
            {#if canManage && item.state === 'active'}
              <Button
                variant="danger"
                small
                busy={retiring === item.id}
                disabled={retiring !== null || activeRoutes.isPlaceholderData}
                onclick={() => retire(item)}
              >
                {retiring === item.id ? 'Retiring…' : 'Retire'}
              </Button>
            {/if}
          </div>
        </td>
      {/snippet}
    </QueryTable>
  </section>
  <section class="section route-section" aria-labelledby="draft-routes-heading">
    <h2 id="draft-routes-heading">Route drafts</h2>
    <QueryTable
      query={drafts}
      rows={drafts.data?.items}
      key={(item) => item.id}
      label="Route drafts table"
      loading="Loading route drafts…"
      columns={[
        'Slug',
        'State',
        'Operations',
        'Targets',
        'Deadline / attempts',
        'Updated',
        'Created by',
        { label: 'Actions', hidden: true }
      ]}
      emptyTitle="No unpublished drafts on this page"
      busy={drafts.isPlaceholderData}
      compact
      emptyWhen={!drafts.data?.items.length}
      pages={{ state: listState.draft, next: drafts.data?.nextCursor, label: 'Route draft pages' }}
    >
      {#snippet row(item)}
        {@const retiringCount = retiringTargets(item.targets)}
        <td>
          <a class="table-link" href={resolve(`routes/${item.id}`)}>{item.slug}</a><br />
          <small>{item.project_name ?? 'Installation-wide'}</small>
        </td>
        <td><span class="badge" class:success={item.state === 'validated'}>{stateTitle(item.state)}</span></td>
        <td>{item.operations.map(stateTitle).join(', ')}</td>
        <td>
          {item.targets.length}{#if retiringCount}<br /><span class="badge warning">{retiringCount} retiring</span>{/if}
        </td>
        <td>{formatInteger(item.overall_timeout_ms)} ms / {item.max_attempts}</td>
        <td>{formatDate(item.updated_at)}</td>
        <td>{item.created_by_email ?? 'A removed account'}</td>
        <td>
          <a class="button button-secondary button-sm" href={resolve(`routes/${item.id}`)}>
            {canManage ? 'Edit draft' : 'View draft'}
          </a>
        </td>
      {/snippet}
    </QueryTable>
  </section>
{/if}

<style>
  .route-section :global(.scroll-table) {
    margin-top: 0;
  }

  .retire-error {
    margin-bottom: 0.75rem;
  }

  .row-actions {
    display: flex;
    gap: 0.5rem;
  }

  td small {
    color: var(--foreground-muted);
  }
</style>
