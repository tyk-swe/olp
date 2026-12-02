<script lang="ts">
  import CopyButton from '#lib/components/CopyButton.svelte';
  import ScrollTable from '#lib/components/ScrollTable.svelte';
  import StatusBadge from '#lib/components/StatusBadge.svelte';
  import type { CodeRoute } from '#lib/features/code-mode/api.js';
  import { shortId, type CodeDirectory } from './inventory';
  import {
    adapterLabel,
    poolKindLabels,
    routeStatusBadge
  } from './presentation';

  let {
    items,
    directory,
    allowed,
    busy,
    onEdit,
    onPublish,
    onConnect,
    onRevisions
  }: {
    items: CodeRoute[];
    directory: CodeDirectory;
    allowed: boolean;
    busy: boolean;
    onEdit: (route: CodeRoute) => void;
    onPublish: (route: CodeRoute) => void;
    onConnect: (route: CodeRoute) => void;
    onRevisions: (route: CodeRoute) => void;
  } = $props();
</script>

<ScrollTable label="Code routes table" {busy}>
  <table class="data-table">
    <thead>
      <tr>
        <th>Route</th>
        <th>Status</th>
        <th>Subscriptions</th>
        <th>Pool</th>
        <th>Models</th>
        <th><span class="sr-only">Actions</span></th>
      </tr>
    </thead>
    <tbody>
      {#each items as route (route.id)}
        {@const status = routeStatusBadge(route)}
        {@const pool = directory.pools.get(route.pool_id)}
        {@const paidCount = Object.keys(route.paid_targets ?? {}).length}
        {@const needsPublish =
          !route.published_at || route.has_unpublished_changes}
        <tr>
          <td>
            <div class="route-name">
              <strong>{route.slug}</strong>
              {#if route.codex_cli_identity}
                <StatusBadge label="Codex identity" tone="warning" />
              {/if}
            </div>
            <div class="route-path">
              <code>/code/{route.slug}</code>
              <CopyButton
                value={`/code/${route.slug}`}
                ariaLabel={`Copy path for ${route.slug}`}
              />
            </div>
          </td>
          <td>
            <StatusBadge label={status.label} tone={status.tone} />
          </td>
          <td>
            <div class="badges">
              {#each route.adapters as adapter (adapter)}
                <span class="badge">{adapterLabel(adapter)}</span>
              {:else}
                {#if !paidCount}
                  <span class="muted">
                    {route.published_at ? 'None' : 'Set on publish'}
                  </span>
                {/if}
              {/each}
              {#if paidCount > 0}
                <span class="badge">Paid API ({paidCount})</span>
              {/if}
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
              {#if route.models.length > 3}
                <span class="muted">+{route.models.length - 3} more</span>
              {/if}
            </div>
          </td>
          <td>
            <div class="row-actions">
              {#if route.published_at && (route.enabled || route.has_unpublished_changes)}
                <button
                  class="button button-sm"
                  class:button-primary={!needsPublish}
                  class:button-secondary={needsPublish}
                  type="button"
                  onclick={() => onConnect(route)}
                >
                  Connect client
                </button>
              {/if}
              {#if allowed && needsPublish}
                <button
                  class="button button-primary button-sm"
                  type="button"
                  disabled={busy}
                  onclick={() => onPublish(route)}
                >
                  {route.published_at ? 'Publish changes' : 'Publish'}
                </button>
              {/if}
              {#if allowed}
                <button
                  class="button button-secondary button-sm"
                  type="button"
                  disabled={busy}
                  onclick={() => onEdit(route)}
                >
                  Edit
                </button>
              {/if}
              {#if allowed && !needsPublish && route.published_at}
                <button
                  class="button button-quiet button-sm"
                  type="button"
                  disabled={busy}
                  onclick={() => onPublish(route)}
                >
                  Republish
                </button>
              {/if}
              {#if route.published_at}
                <button
                  class="button button-quiet button-sm"
                  type="button"
                  onclick={() => onRevisions(route)}
                >
                  Revisions
                </button>
              {/if}
            </div>
          </td>
        </tr>
      {/each}
    </tbody>
  </table>
</ScrollTable>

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

  .muted {
    color: var(--foreground-muted);
    font-size: var(--text-caption);
  }
</style>
