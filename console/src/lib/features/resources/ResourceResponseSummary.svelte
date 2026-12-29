<script lang="ts">
  import Advanced from '#lib/components/Advanced.svelte';
  import CodeBlock from '#lib/components/CodeBlock.svelte';
  import StatusBadge from '#lib/components/StatusBadge.svelte';
  import { summarizeResourceResponse } from './responseSummary';

  let {
    text,
    emptyMessage,
    codeLabel = 'Raw JSON response'
  }: { text: string; emptyMessage?: string; codeLabel?: string } = $props();

  const summary = $derived(summarizeResourceResponse(text));
</script>

{#if text || emptyMessage}
  <div class="response-summary">
    {#if summary.length > 0}
      <dl class="detail-list summary-list">
        {#each summary as entry (entry.key)}
          <dt>{entry.label}</dt>
          <dd>
            {#if entry.badge}
              <StatusBadge label={entry.value} tone={entry.tone} />
            {:else if entry.mono}
              <code class="mono">{entry.value}</code>
            {:else}
              {entry.value}
            {/if}
          </dd>
        {/each}
      </dl>
    {:else if emptyMessage}
      <p class="section-help">{emptyMessage}</p>
    {/if}
    {#if text}
      <Advanced label={codeLabel}>
        <CodeBlock label={codeLabel}>{text}</CodeBlock>
      </Advanced>
    {/if}
  </div>
{/if}

<style>
  .response-summary {
    display: grid;
    gap: var(--space);
  }

  .summary-list {
    padding: var(--space-tight) var(--space);
    border: 1px solid var(--border);
    border-radius: var(--radius-card);
    background: var(--surface-raised);
  }

  dd code {
    overflow-wrap: anywhere;
  }
</style>
