<script lang="ts">
  import TruncatedValue from '#lib/components/TruncatedValue.svelte';
  import type { EntityLookup } from '#lib/domain/entityLookup.svelte.js';

  let {
    id,
    lookup,
    name,
    inline = false,
    interactive = true,
    fallback = 'None'
  }: {
    id: string | null | undefined;
    lookup?: EntityLookup;
    name?: string;
    inline?: boolean;
    interactive?: boolean;
    fallback?: string;
  } = $props();

  const resolvedName = $derived.by(() => {
    const candidate = (name ?? (id ? lookup?.name(id) : undefined))?.trim();
    return candidate ? candidate : undefined;
  });
</script>

{#if !id}
  {fallback}
{:else if resolvedName && resolvedName !== id}
  <span class="entity-name" class:is-inline={inline}>
    {#if inline && interactive}
      <TruncatedValue
        value={id}
        display={resolvedName}
        label={`${resolvedName} ID`}
        valueMono
        class="entity-name-label"
      />
    {:else}
      <span class="entity-name-label">{resolvedName}</span>
      {#if !inline}<code class="entity-name-id">{id}</code>{/if}
    {/if}
  </span>
{:else}
  <code class="entity-name-fallback">{id}</code>
{/if}

<style>
  .entity-name {
    display: inline-flex;
    flex-direction: column;
    gap: 0.125rem;
    min-width: 0;
    vertical-align: top;
  }

  .entity-name.is-inline {
    display: inline;
    vertical-align: baseline;
  }

  .entity-name-label {
    font-weight: 500;
    overflow-wrap: anywhere;
  }

  .entity-name.is-inline .entity-name-label {
    font-weight: inherit;
  }

  .entity-name-id {
    color: var(--foreground-muted);
    font-size: var(--text-caption);
    line-height: 1.3;
    overflow-wrap: anywhere;
  }
</style>
