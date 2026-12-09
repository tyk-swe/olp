<script lang="ts">
  import Button from '#lib/components/Button.svelte';
  import CopyButton from '#lib/components/CopyButton.svelte';
  import QueryTable from '#lib/components/QueryTable.svelte';
  import StatusBadge from '#lib/components/StatusBadge.svelte';
  import type { CursorPage } from '#lib/management/http.js';
  import type { CursorHistory } from '#lib/listing/pagination.js';
  import type { CodeRoute } from '#lib/features/code-mode/api.js';
  import { shortId, type CodeDirectory } from './inventory';
  import { adapterLabel, poolKindLabels, routeStatusBadge } from './presentation';

  type RouteQuery = {
    data?: CursorPage<CodeRoute>;
    error: unknown;
    isError: boolean;
    isFetching: boolean;
    isPending: boolean;
    isPlaceholderData?: boolean;
    refetch: () => Promise<unknown>;
  };

  let {
    query,
    items,
    paging,
    directory,
    allowed,
    busy,
    onCreate,
    onQuickSetup,
    onEdit,
    onPublish,
    onConnect,
    onRevisions
  }: {
    query?: RouteQuery;
    items?: CodeRoute[];
    paging?: CursorHistory;
    directory: CodeDirectory;
    allowed: boolean;
    busy: boolean;
    onCreate?: () => void;
    onQuickSetup?: () => void;
    onEdit: (route: CodeRoute) => void;
    onPublish: (route: CodeRoute) => void;
    onConnect: (route: CodeRoute) => void;
    onRevisions: (route: CodeRoute) => void;
  } = $props();

  const tableQuery = $derived(
    query ?? {
      data: { items: items ?? [], nextCursor: null },
      error: null,
      isError: false,
      isFetching: false,
      isPending: false,
      refetch: async () => {}
    }
  );
</script>

{#snippet emptyAction()}
  {#if allowed && onCreate}
    <div class="empty-actions">
      {#if onQuickSetup}<Button variant="primary" onclick={onQuickSetup}>Quick setup</Button>{/if}
      <Button onclick={onCreate}>Create route manually</Button>
    </div>
  {/if}
{/snippet}

<QueryTable
  query={tableQuery}
  rows={items ?? tableQuery.data?.items}
  key={(route) => route.id}
  label="Code routes table"
  loading="Loading routes…"
  columns={['Route', 'Status', 'Subscriptions', 'Pool', 'Models', { label: 'Actions', hidden: true }]}
  emptyTitle="No code routes yet"
  emptyText="Connect a subscription account, assign an API key, and generate setup for Codex CLI, Claude Code, or OpenCode in one guided flow."
  {emptyAction}
  pages={query && paging ? { state: paging, next: query.data?.nextCursor, label: 'routes pages' } : undefined}
>
  {#snippet row(route)}
    {@const status = routeStatusBadge(route)}
    {@const pool = directory.pools.get(route.pool_id)}
    {@const paidCount = Object.keys(route.paid_targets ?? {}).length}
    {@const needsPublish = !route.published_at || route.has_unpublished_changes}
    <td>
      <div class="route-name">
        <strong>{route.slug}</strong>
        {#if route.codex_cli_identity}<StatusBadge label="Codex identity" tone="warning" />{/if}
      </div>
      <div class="route-path">
        <code>/code/{route.slug}</code>
        <CopyButton value={`/code/${route.slug}`} ariaLabel={`Copy path for ${route.slug}`} />
      </div>
    </td>
    <td><StatusBadge label={status.label} tone={status.tone} /></td>
    <td>
      <div class="badges">
        {#each route.adapters as adapter (adapter)}
          <span class="badge">{adapterLabel(adapter)}</span>
        {:else}
          {#if !paidCount}<span class="muted">{route.published_at ? 'None' : 'Set on publish'}</span>{/if}
        {/each}
        {#if paidCount > 0}<span class="badge">Paid API ({paidCount})</span>{/if}
      </div>
    </td>
    <td>
      {#if pool}
        <span>{pool.name}</span>
        <br />
        <small class="muted">{poolKindLabels[pool.kind]}</small>
      {:else}
        <code>{shortId(route.pool_id)}</code>
      {/if}
    </td>
    <td>
      <div class="models">
        {#each route.models.slice(0, 3) as model (model)}
          <code class="model-pill">{model}</code>
        {/each}
        {#if route.models.length > 3}<span class="muted">+{route.models.length - 3} more</span>{/if}
      </div>
    </td>
    <td>
      <div class="row-actions">
        {#if route.published_at && (route.enabled || route.has_unpublished_changes)}
          <Button small variant={needsPublish ? 'secondary' : 'primary'} onclick={() => onConnect(route)}>
            Connect client
          </Button>
        {/if}
        {#if allowed && needsPublish}
          <Button variant="primary" small disabled={busy} onclick={() => onPublish(route)}>
            {route.published_at ? 'Publish changes' : 'Publish'}
          </Button>
        {/if}
        {#if allowed}<Button small disabled={busy} onclick={() => onEdit(route)}>Edit</Button>{/if}
        {#if allowed && !needsPublish && route.published_at}
          <Button variant="quiet" small disabled={busy} onclick={() => onPublish(route)}>Republish</Button>
        {/if}
        {#if route.published_at}
          <Button variant="quiet" small onclick={() => onRevisions(route)}>Revisions</Button>
        {/if}
      </div>
    </td>
  {/snippet}
</QueryTable>

<style>
  .route-name {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 0.4rem;
  }

  .route-path {
    display: inline-flex;
    align-items: center;
    gap: 0.35rem;
    margin-top: 0.2rem;
    color: var(--foreground-muted);
    font-size: var(--text-caption);
    white-space: nowrap;
  }

  .badges,
  .models {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 0.35rem;
  }

  .model-pill {
    padding: 0.1rem 0.45rem;
    border-radius: var(--radius-field);
    background: var(--surface-hover);
    font-size: var(--text-caption);
  }

  .row-actions {
    display: flex;
    flex-wrap: wrap;
    justify-content: flex-end;
    gap: 0.375rem;
  }

  .empty-actions {
    display: flex;
    flex-wrap: wrap;
    justify-content: center;
    gap: 0.5rem;
  }

  .muted {
    font-size: var(--text-caption);
  }
</style>
