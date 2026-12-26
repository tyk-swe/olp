<script lang="ts">
  import { resolve } from '$app/paths';
  import Menu from '#lib/components/Menu.svelte';
  import Button from '#lib/components/Button.svelte';
  import CopyButton from '#lib/components/CopyButton.svelte';
  import QueryTable from '#lib/components/QueryTable.svelte';
  import StatusBadge from '#lib/components/StatusBadge.svelte';
  import type { CursorPage } from '#lib/management/http.js';
  import type { CursorHistory } from '#lib/listing/pagination.js';
  import type { CodePool, CodeRoute } from '#lib/features/code-mode/api.js';
  import { needsGeminiTranslation } from './routeDraft.js';
  import { poolAccounts, shortId, type CodeDirectory } from '#lib/features/code-mode/inventory.js';
  import {
    accountStatusBadge,
    adapterLabel,
    poolKindLabels,
    routeStatusBadge,
    runnerSummary
  } from '#lib/features/code-mode/presentation.js';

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
    paging,
    directory,
    allowed,
    busy,
    publishingRouteId = '',
    canViewActivity = false,
    onEditPool,
    onCreate,
    onQuickSetup,
    onEdit,
    onPublish,
    onConnect,
    onRevisions
  }: {
    query: RouteQuery;
    paging: CursorHistory;
    directory: CodeDirectory;
    allowed: boolean;
    busy: boolean;
    publishingRouteId?: string;
    canViewActivity?: boolean;
    onEditPool?: (pool: CodePool) => void;
    onCreate?: () => void;
    onQuickSetup?: () => void;
    onEdit: (route: CodeRoute) => void;
    onPublish: (route: CodeRoute) => void;
    onConnect: (route: CodeRoute) => void;
    onRevisions: (route: CodeRoute) => void;
  } = $props();
</script>

{#snippet emptyAction()}
  {#if allowed && onCreate && !paging.cursor}
    <div class="empty-actions">
      {#if onQuickSetup}<Button variant="primary" onclick={onQuickSetup}>Set up a client</Button>{/if}
      <Button onclick={onCreate}>Create route manually</Button>
    </div>
  {/if}
{/snippet}

<QueryTable
  {query}
  rows={query.data?.items}
  key={(route) => route.id}
  label="Code routes table"
  loading="Loading routes…"
  columns={['Route', 'Status', 'Pool', 'Targets and models', { label: 'Actions', hidden: true }]}
  emptyTitle={allowed && !paging.cursor ? 'Connect your coding client' : 'No code routes yet'}
  emptyText={allowed && !paging.cursor
    ? 'Use a subscription account or configure a paid API route.'
    : 'No code routes match this page yet.'}
  {emptyAction}
  {busy}
  updating={query.isPlaceholderData}
  pages={paging.cursor || query.data?.nextCursor
    ? { state: paging, next: query.data?.nextCursor, label: 'routes pages' }
    : undefined}
>
  {#snippet row(route)}
    {@const status = routeStatusBadge(route)}
    {@const pool = directory.pools.get(route.pool_id)}
    {@const requiresTranslation =
      route.enabled &&
      !route.translation &&
      needsGeminiTranslation(
        poolAccounts(pool, [...directory.accounts.values()]),
        route.models,
        route.paid_participation ? route.paid_targets : {}
      )}
    {@const paidCount = Object.keys(route.paid_targets ?? {}).length}
    {@const fallbackCount = Object.keys(route.paid_fallback_targets ?? {}).length}
    {@const needsPublish = !route.published_at || route.has_unpublished_changes}
    <td>
      <div class="route-name">
        <strong>{route.slug}</strong>
        {#if route.codex_cli_identity}<StatusBadge label="Codex identity" tone="warning" />{/if}
      </div>
      <div class="route-path">
        <code>/code/{route.slug}</code>
        <CopyButton
          iconOnly
          class="button button-quiet button-icon button-sm"
          value={`/code/${route.slug}`}
          ariaLabel={`Copy path for ${route.slug}`}
        />
      </div>
    </td>
    <td><StatusBadge label={status.label} tone={status.tone} /></td>
    <td>
      {#if route.published_at && route.has_unpublished_changes}<small>Draft pool</small>{/if}
      {pool?.name ?? shortId(route.pool_id)}
      {#if pool}
        <small>{poolKindLabels[pool.kind]}</small>
        {#if route.enabled && pool.api_key_ids.length === 0}
          <div>
            <StatusBadge label="No keys assigned" tone="warning" />
            {#if allowed && onEditPool}<Button
                busy={false}
                variant="quiet"
                small
                disabled={busy}
                srContext={pool.name}
                onclick={() => onEditPool?.(pool)}
              >
                Edit pool
              </Button>{/if}
          </div>
        {/if}
      {/if}
    </td>
    <td>
      <details>
        <summary>
          {#if needsPublish}Draft ·
          {:else if route.adapters.length}{route.adapters.map(adapterLabel).join(', ')} ·
          {/if}
          {#if paidCount}Paid API ·
          {/if}
          {#if fallbackCount}Paid fallback ·
          {/if}
          {route.models.length}
          {route.models.length === 1 ? 'model' : 'models'}
        </summary>
        {#if route.has_unpublished_changes && route.adapters.length}
          <small>Published adapters · {route.adapters.map(adapterLabel).join(', ')}</small>
        {/if}
        {#if paidCount}<small>Paid API ({paidCount})</small>{/if}
        {#if fallbackCount}<small>Paid fallback ({fallbackCount})</small>{/if}
        {#each route.models as model (model)}
          {@const target = route.paid_targets?.[model] ?? route.paid_fallback_targets?.[model]}
          {@const account = target?.runner_id ? directory.accounts.get(target.runner_id) : undefined}
          <div>
            <code>{model}</code>
            {#if target}
              <small>
                {route.paid_targets?.[model] ? 'Direct' : 'Fallback'} · {shortId(target.provider_id)} / {shortId(
                  target.slot_id
                )}
                {#if target.runner_id}
                  · {account?.name ?? shortId(target.runner_id)}{/if}
                {#if account?.runner}
                  · {runnerSummary(account.runner)} · {accountStatusBadge(account).label}{/if}
              </small>
            {/if}
          </div>
        {/each}
      </details>
      {#if allowed && requiresTranslation}
        <small>Edit this route to enable Google Gemini translation before publishing.</small>
      {/if}
    </td>
    <td>
      <div class="row-actions">
        {#if route.published_at && (route.enabled || route.has_unpublished_changes)}
          <Button
            small
            title={`Connect to published revision ${route.revision}`}
            variant={allowed && needsPublish ? 'secondary' : 'primary'}
            srContext={`to ${route.slug}`}
            onclick={() => onConnect(route)}
          >
            Connect
          </Button>
        {/if}
        {#if allowed}<Button small disabled={busy} busy={false} srContext={route.slug} onclick={() => onEdit(route)}>
            Edit
          </Button>{/if}
        {#if allowed && !requiresTranslation && needsPublish}
          <Button
            variant="primary"
            small
            disabled={busy}
            busy={publishingRouteId === route.id}
            srContext={route.slug}
            onclick={() => onPublish(route)}
          >
            {route.published_at ? 'Publish changes' : 'Publish'}
          </Button>
        {/if}
        {#if canViewActivity || route.published_at}
          <Menu label={`More actions for ${route.slug}`}>
            {#if canViewActivity}
              <a href={resolve(`code-mode/activity?project_id=${route.project_id}&route_id=${route.id}`)}>
                View activity <span class="sr-only">for {route.slug}</span>
              </a>
            {/if}
            {#if route.published_at}
              <button type="button" onclick={() => onRevisions(route)}>Revisions</button>
            {/if}
            {#if allowed && !requiresTranslation && !needsPublish}
              <button type="button" disabled={busy} onclick={() => onPublish(route)}>Republish</button>
            {/if}
          </Menu>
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
    overflow-wrap: anywhere;
  }

  details {
    max-width: 22rem;
    overflow-wrap: anywhere;
  }

  @media (min-width: 48.01rem) {
    .row-actions {
      flex-wrap: nowrap;
    }
    .route-path {
      min-width: 12rem;
    }
    details {
      min-width: 8.25rem;
    }
  }
  .empty-actions {
    display: flex;
    flex-wrap: wrap;
    justify-content: center;
    gap: 0.5rem;
  }
</style>
