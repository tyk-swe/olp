<script lang="ts">
  import Button from '#lib/components/Button.svelte';
  import Callout from '#lib/components/Callout.svelte';
  import PageHeader from '#lib/components/PageHeader.svelte';
  import PageTitle from '#lib/shell/branding/PageTitle.svelte';
  import QueryError from '#lib/components/QueryError.svelte';
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import QueryTable from '#lib/components/QueryTable.svelte';

  import { confirmAction } from '#lib/components/confirm.js';
  import { useMutation } from '#lib/editing/action.svelte.js';

  import { cursorPaginationProps } from '#lib/listing/pagination.js';
  import { retiringTargets } from '#lib/features/routes/drafts/routeTargetModel.js';

  import { resolve } from '$app/paths';
  import { createQuery, keepPreviousData, useQueryClient } from '@tanstack/svelte-query';
  import { errorMessage } from '#lib/management/http.js';
  import { listRouteDraftPage, retireRoute } from '#lib/features/routes/api.js';
  import { listRoutePage, routeKeys, type ActiveRoute } from '#lib/domain/routes/api.js';
  import { getOverview, overviewKeys } from '#lib/features/overview/api.js';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import { formatDate, stateTitle } from '#lib/format.js';
  import type { RouteListState } from '#lib/features/routes/routeListState.js';
  import { routePublishHandoff } from '#lib/features/routes/routePublishHandoff.svelte.js';

  let { listState = $bindable() }: { listState: RouteListState } = $props();
  const access = useRole();
  const canManage = $derived(access.allows('POST /api/v1/routes'));
  const canCreateKey = $derived(access.allows('POST /api/v1/api-keys'));
  const canTestPlayground = $derived(access.allows('POST /api/v1/playground'));
  const queryClient = useQueryClient();
  const retireMutation = useMutation();
  const retiring = $derived(retireMutation.key || null);
  const published = $derived(routePublishHandoff.current);
  const overview = createQuery(() => ({
    queryKey: overviewKeys.summary(),
    queryFn: ({ signal }) => getOverview(signal),
    enabled: Boolean(published) && access.allows('GET /api/v1/overview')
  }));
  const nextHandoff = $derived.by(() => {
    if (!published) return null;
    if (!overview.data?.usable_api_key && canCreateKey) {
      return {
        label: 'Create an API key',
        href: resolve('keys/new'),
        description: `Route ${published.slug} (revision ${published.revision}) is live. Create an API key to authenticate requests.`
      };
    }
    if (canTestPlayground) {
      return {
        label: 'Test in Playground',
        href: `${resolve('playground')}?route=${encodeURIComponent(published.slug)}`,
        description: `Route ${published.slug} (revision ${published.revision}) is live and ready to verify in Playground.`
      };
    }
    return { label: '', href: '', description: `Route ${published.slug} (revision ${published.revision}) is live.` };
  });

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
<PageHeader title="Routes">
  {#snippet actions()}
    {#if canManage}<a class="button button-primary" href={resolve('routes/new')}>New route</a>{/if}
  {/snippet}
</PageHeader>
{#if nextHandoff}
  <div class="publish-handoff">
    <Callout tone="success" title="Route published">
      {nextHandoff.description}
      {#snippet actions()}
        {#if nextHandoff.href}
          <a
            class="button button-primary button-sm"
            href={nextHandoff.href}
            onclick={() => routePublishHandoff.clear()}
          >
            {nextHandoff.label}
          </a>
        {/if}
        <Button variant="quiet" small onclick={() => routePublishHandoff.clear()}>Dismiss</Button>
      {/snippet}
    </Callout>
  </div>
{/if}
{#if retireMutation.error}<div class="retire-error"><FormErrorSummary message={retireMutation.error} /></div>{/if}
<QueryTable
  query={activeRoutes}
  rows={activeRoutes.data?.items}
  key={(item) => item.id}
  label="Routes"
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
  emptyTitle="No published routes"
  emptyText="Create and publish a route to expose an OpenAI-compatible model endpoint."
  busy={activeRoutes.isPlaceholderData}
  compact
  emptyWhen={!activeRoutes.data?.items.length}
  pages={{ state: listState.route, next: activeRoutes.data?.nextCursor, label: 'Published route pages' }}
>
  {#snippet emptyAction()}
    {#if canManage}
      <a class="button button-primary" href={resolve('routes/new')}>New route</a>
    {/if}
  {/snippet}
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
        {#if canTestPlayground && item.state === 'active'}
          <a
            class="button button-secondary button-sm"
            href={`${resolve('playground')}?route=${encodeURIComponent(item.slug)}`}
          >
            Test in Playground
          </a>
        {/if}
        {#if canManage && item.state === 'active'}
          <a class="button button-secondary button-sm" href={resolve(`routes/${item.id}`)}>Edit</a>
        {/if}
        <a class="button button-secondary button-sm" href={resolve(`routes/${item.id}/revisions`)}> History </a>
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
<QueryError query={drafts} title="Could not load drafts" />
{#if drafts.data?.items.length}
  <section class="section route-section" aria-labelledby="draft-routes-heading">
    <h2 id="draft-routes-heading">Unpublished drafts</h2>
    <QueryTable
      query={drafts}
      rows={drafts.data?.items}
      key={(item) => item.id}
      label="Unpublished drafts table"
      loading="Loading route drafts…"
      columns={['Model slug', 'Updated', { label: 'Actions', hidden: true }]}
      emptyTitle="No unpublished drafts"
      emptyText="Draft routes waiting for activation will appear here."
      busy={drafts.isPlaceholderData}
      compact
      pages={{ state: listState.draft, next: drafts.data?.nextCursor, label: 'Route draft pages' }}
    >
      {#snippet row(item)}
        <td><code>{item.slug}</code><br /><small>{item.project_name ?? 'Installation-wide'}</small></td>
        <td>{formatDate(item.updated_at)}</td>
        <td>
          <a class="button button-secondary button-sm" href={resolve(`routes/${item.id}?draft=1`)}>
            {canManage ? 'Edit draft' : 'View draft'}
          </a>
        </td>
      {/snippet}
    </QueryTable>
  </section>
{:else if drafts.isSuccess && listState.draft.history.length}
  <Button small onclick={cursorPaginationProps(listState.draft, null).onPrevious}>Previous drafts</Button>
{/if}

<style>
  .route-section :global(.scroll-table) {
    margin-top: 0;
  }

  .publish-handoff,
  .retire-error {
    margin-bottom: 0.75rem;
  }

  .row-actions {
    display: flex;
    gap: 0.5rem;
  }
</style>
