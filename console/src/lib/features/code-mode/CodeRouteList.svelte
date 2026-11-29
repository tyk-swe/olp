<script lang="ts">
  import RouteRevisions from './RouteRevisions.svelte';
  import ClientConfiguration from './ClientConfiguration.svelte';
  import ResourceCard from './ResourceCard.svelte';
  import { formatDate } from '#lib/format.js';
  import { adapterLabel } from './presentation';
  import type { CodeRoute } from '#lib/features/code-mode/api.js';

  let {
    items,
    allowed,
    busy,
    detail = $bindable(),
    gatewayURL,
    onEdit,
    onPublish
  }: {
    items: CodeRoute[];
    allowed: boolean;
    busy: boolean;
    detail: string;
    gatewayURL: string;
    onEdit: (route: CodeRoute) => void;
    onPublish: (route: CodeRoute) => void;
  } = $props();
</script>

<p class="section-help">
  A route's base path selects its policy, and each request goes to a pool
  account that lists the model and serves the client's protocol. Republish after
  connection edits, while pool, account and key permissions apply immediately.
</p>
{#each items as route (route.id)}
  {#snippet actions()}
    {#if allowed}
      <button
        class="button button-primary button-sm"
        type="button"
        disabled={busy}
        onclick={() => onPublish(route)}
      >
        Publish route
      </button>
      <button
        class="button button-secondary button-sm"
        type="button"
        disabled={busy}
        onclick={() => onEdit(route)}
      >
        Edit draft
      </button>
    {/if}
    <button
      class="button button-quiet button-sm"
      type="button"
      aria-expanded={detail === route.id}
      onclick={() => (detail = detail === route.id ? '' : route.id)}
    >
      Revisions and client setup
    </button>
  {/snippet}
  <ResourceCard title={route.slug} {actions}>
    <dl class="detail-list">
      <dt>Base path</dt>
      <dd><code>/code/{route.slug}</code></dd>
      <dt>Published subscriptions</dt>
      <dd class="badges">
        {#each route.adapters as adapter (adapter)}
          <span class="badge">{adapterLabel(adapter)}</span>
        {:else}
          {route.published_at
            ? 'No subscription adapter is published'
            : 'Set at publication'}
        {/each}
      </dd>
      <dt>Paid native models</dt>
      <dd>
        {Object.keys(route.paid_targets ?? {}).join(', ') || 'None'}
      </dd>
      <dt>Draft models</dt>
      <dd>{route.models.join(', ')}</dd>
      <dt>Draft pool</dt>
      <dd>{route.pool_id}</dd>
      <dt>Draft Codex CLI identity compatibility</dt>
      <dd>
        {route.codex_cli_identity
          ? 'Enabled, requires publication'
          : 'Disabled'}
      </dd>
      <dt>Draft enabled</dt>
      <dd>{route.enabled ? 'Yes' : 'No'}</dd>
      <dt>Latest publication</dt>
      <dd>
        {route.published_at
          ? `Revision ${route.revision} · ${formatDate(route.published_at)}`
          : 'Not published'}
      </dd>
    </dl>
    {#if detail === route.id}
      <RouteRevisions id={route.id} />
      {#if route.published_at}<ClientConfiguration {route} {gatewayURL} />
      {:else}<p class="section-help">
          Publish this route before generating client configuration.
        </p>{/if}
    {/if}
  </ResourceCard>
{/each}

<style>
  .badges {
    display: flex;
    flex-wrap: wrap;
    gap: 0.4rem;
  }
</style>
