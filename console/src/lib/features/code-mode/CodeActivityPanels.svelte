<script lang="ts">
  import { formatDate, stateTitle } from '#lib/format.js';
  import type { components } from '#lib/management/schema.js';
  import { shortId, type CodeDirectory } from './inventory';
  import { refusalAdvice, tokenCount, utcWindowStart } from './presentation';
  import ResourceCard from './ResourceCard.svelte';

  type CodeRefusal = components['schemas']['CodeRefusal'];
  type CodeTokenWindow = components['schemas']['CodeTokenWindows'];

  let {
    kind,
    refusals = [],
    windows = [],
    directory
  }: {
    kind: 'refusals' | 'token-windows';
    refusals?: readonly CodeRefusal[];
    windows?: readonly CodeTokenWindow[];
    directory: CodeDirectory;
  } = $props();
</script>

{#if kind === 'refusals'}
  {#each refusals as refusal (refusal.id)}
    {@const route = directory.routes.get(refusal.route_id)}
    {@const keyName = directory.keys.get(refusal.api_key_id)}
    <ResourceCard title={refusal.code}>
      <dl class="detail-list">
        <dt>When</dt>
        <dd>{formatDate(refusal.occurred_at)}</dd>
        <dt>Route</dt>
        <dd>{route ? `/code/${route.slug}` : shortId(refusal.route_id)}</dd>
        <dt>API key</dt>
        <dd>{keyName ?? shortId(refusal.api_key_id)}</dd>
        {#if refusal.end_user_digest}
          <dt>End user</dt>
          <dd><code>{shortId(refusal.end_user_digest)}</code></dd>
        {/if}
      </dl>
      <p class="section-help">{refusalAdvice(refusal.code)}</p>
    </ResourceCard>
  {/each}
{:else}
  <p class="section-help">
    Reserved totals include in-flight and uncertain reservations. Check Attempts
    to inspect individual requests.
  </p>
  {#each windows as budget (budget.id)}
    <ResourceCard title={`Budget ${shortId(budget.id)}`}>
      {#each budget.windows as window (`${window.period}:${window.starts_at}`)}
        <dl class="detail-list">
          <dt>Window</dt>
          <dd>
            {stateTitle(window.period)} · {utcWindowStart(window.starts_at)}
          </dd>
          <dt>Reserved (pending + uncertain)</dt>
          <dd>{tokenCount(window.reserved)}</dd>
          <dt>Measured tokens</dt>
          <dd>{tokenCount(window.measured)}</dd>
        </dl>
      {:else}
        <p class="section-help">No recorded budget windows.</p>
      {/each}
    </ResourceCard>
  {/each}
{/if}
