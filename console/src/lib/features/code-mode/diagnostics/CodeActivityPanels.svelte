<script lang="ts">
  import Button from '#lib/components/Button.svelte';
  import CopyButton from '#lib/components/CopyButton.svelte';
  import TruncatedValue from '#lib/components/TruncatedValue.svelte';
  import { formatDate, stateTitle } from '#lib/format.js';
  import type { components } from '#lib/management/schema.js';
  import { shortId, type CodeDirectory } from '#lib/features/code-mode/inventory.js';
  import { refusalAdvice, utcWindowStart } from './activityPresentation.js';
  import { tokenCount } from '#lib/features/code-mode/presentation.js';
  import ResourceCard from '#lib/features/code-mode/ResourceCard.svelte';

  type CodeRefusal = components['schemas']['CodeRefusal'];
  type CodeTokenWindow = components['schemas']['CodeTokenWindows'];

  let {
    kind,
    refusals = [],
    windows = [],
    directory,
    onFilterEndUser
  }: {
    kind: 'refusals' | 'token-windows';
    refusals?: readonly CodeRefusal[];
    windows?: readonly CodeTokenWindow[];
    directory: CodeDirectory;
    onFilterEndUser?: (digest: string) => void;
  } = $props();
</script>

{#if kind === 'refusals'}
  {#each refusals as refusal (refusal.id)}
    {@const route = directory.routes.get(refusal.route_id)}
    {@const keyName = directory.keys.get(refusal.api_key_id)}
    <ResourceCard title={stateTitle(refusal.code.replace(/^code_/, ''))}>
      <p class="section-help">{refusalAdvice(refusal.code)}</p>
      <dl class="detail-list">
        <dt>Error code</dt>
        <dd><code>{refusal.code}</code></dd>
        <dt>When</dt>
        <dd>{formatDate(refusal.occurred_at)}</dd>
        <dt>Route</dt>
        <dd>{route ? `/code/${route.slug}` : shortId(refusal.route_id)}</dd>
        <dt>API key</dt>
        <dd>{keyName ?? shortId(refusal.api_key_id)}</dd>
        {#if refusal.end_user_digest}
          <dt>End user</dt>
          <dd class="id-cell">
            <TruncatedValue
              value={refusal.end_user_digest}
              display={shortId(refusal.end_user_digest)}
              label="End-user hash"
              mono
            />
            <CopyButton
              value={refusal.end_user_digest}
              label="Copy"
              context="end-user hash"
              class="button button-quiet button-sm"
            />
            {#if onFilterEndUser}
              <Button
                variant="quiet"
                small
                srContext={`by end user ${shortId(refusal.end_user_digest)}`}
                onclick={() => onFilterEndUser(refusal.end_user_digest!)}
              >
                Filter
              </Button>
            {/if}
          </dd>
        {/if}
      </dl>
    </ResourceCard>
  {/each}
{:else}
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

<style>
  .id-cell {
    display: inline-flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 0.35rem;
  }
</style>
