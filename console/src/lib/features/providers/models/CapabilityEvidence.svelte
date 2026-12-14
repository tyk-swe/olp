<script lang="ts">
  import type { ProviderModel } from './models.js';
  import { formatDate } from '#lib/format.js';

  let { model }: { model: ProviderModel } = $props();

  function scope(source: string): string {
    switch (source) {
      case 'certified':
        return 'Tested server contract';
      case 'declared':
        return 'Declared by operator';
      case 'stale':
        return 'Stale contract test';
      default:
        return 'Unknown evidence';
    }
  }
</script>

<div class="capability-evidence" aria-label="Scoped capability evidence">
  <p>
    Model identity:
    {model.discovered_at ? `discovered ${formatDate(model.discovered_at)}` : 'manually declared or unknown'}.
  </p>
  {#if model.capabilities.length}
    <ul>
      {#each model.capabilities as capability (`${capability.operation}-${capability.surface}-${capability.mode}`)}
        <li>
          <code>
            {capability.operation}/{capability.surface}/{capability.mode}
          </code>
          · {scope(capability.source)}
          {#if capability.source === 'certified' && capability.certified_at}
            · <time datetime={capability.certified_at}>
              {formatDate(capability.certified_at)}
            </time>
          {/if}
        </li>
      {/each}
    </ul>
  {:else}
    <p>Operation evidence unknown; no reviewed tuple is present.</p>
  {/if}
</div>

<style>
  .capability-evidence {
    display: grid;
    gap: 0.5rem;
    padding: 0.75rem 0.875rem;
    border-radius: var(--radius-card);
    background: var(--surface-subtle);
    font-size: var(--text-control-sm);
  }

  ul {
    display: grid;
    gap: 0.25rem;
  }
</style>
