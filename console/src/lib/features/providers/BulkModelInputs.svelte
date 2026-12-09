<script lang="ts">
  import SelectField from '#lib/components/SelectField.svelte';
  import type { ProviderModel } from './models.js';

  let {
    items,
    operation = $bindable(),
    selected = $bindable(),
    busy,
    canManage
  }: { items: ProviderModel[]; operation: string; selected: string[]; busy: boolean; canManage: boolean } = $props();
</script>

<SelectField
  label="Capabilities to validate"
  bind:value={operation}
  disabled={busy || !canManage}
  options={{
    configured: 'Keep configured capabilities',
    generation: 'Generation (unary and streaming)',
    embeddings: 'Embeddings',
    token_count: 'Token count'
  }}
/>
<div class="model-list">
  {#each items as model (model.id)}<label class="check-field">
      <input type="checkbox" value={model.id} bind:group={selected} disabled={!canManage || busy} /><span>
        {model.display_name}<small>{model.upstream_model}</small>
      </span>
    </label>{/each}
</div>

<style>
  .model-list {
    display: grid;
    max-height: 20rem;
    grid-template-columns: repeat(auto-fit, minmax(15rem, 1fr));
    gap: 0.25rem;
    overflow: auto;
  }

  .model-list label {
    align-items: start;
    padding: 0.5rem 0.625rem;
    border-radius: var(--radius-item);
  }

  @media (hover: hover) {
    .model-list label:hover {
      background: var(--surface-hover);
    }
  }

  small {
    display: block;
    overflow-wrap: anywhere;
    color: var(--foreground-muted);
  }
</style>
