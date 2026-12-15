<script lang="ts">
  import { createQuery } from '@tanstack/svelte-query';
  import CommandSnippet from '#lib/components/CommandSnippet.svelte';
  import Button from '#lib/components/Button.svelte';
  import QueryView from '#lib/components/QueryView.svelte';
  import StatusBadge from '#lib/components/StatusBadge.svelte';
  import { pluginQueries } from '#lib/domain/plugins/queries.js';
  import { stateTitle } from '#lib/format.js';
  import type { StageSource } from './stage.js';

  let { term, stage }: { term: string; stage?: (input: StageSource) => void } = $props();
  const registry = createQuery(pluginQueries.registry);
  const matches = $derived(
    registry.data?.items.filter((item) =>
      [item.package, item.name, item.description, ...item.auth_types, ...item.suggested_origins]
        .join(' ')
        .toLowerCase()
        .includes(term)
    ) ?? []
  );
</script>

<section class="stack">
  <h2>Magpie community providers</h2>
  <QueryView
    query={registry}
    loading="Loading community providers…"
    failure="The community registry is unavailable. You can still install a custom plugin."
    keepOnRefreshError
  >
    <div class="directory">
      {#each matches as item (item.package)}
        <article class="card stack-card">
          <h3>{item.name}</h3>
          <code>{item.package}</code>
          <p>{item.description}</p>
          {#if item.auth_types.length}<div class="page-actions">
              {#each item.auth_types as auth (auth)}<StatusBadge label={stateTitle(auth)} />{/each}
            </div>{/if}
          {#if item.suggested_origins.length}<small>Suggested origins · {item.suggested_origins.join(', ')}</small>{/if}
          {#if stage}<Button class="self-start" onclick={() => stage?.({ kind: 'source', source: item.source })}>
              Install
            </Button>
          {:else}<CommandSnippet value={`olp-runner stage --source ${item.source} --dir DIR`} />{/if}
        </article>
      {:else}<p class="section-help">No matching providers.</p>{/each}
    </div>
  </QueryView>
</section>

<style>
  .directory {
    display: grid;
    gap: var(--space);
    grid-template-columns: repeat(auto-fill, minmax(min(100%, 21rem), 1fr));
  }
  article {
    margin: 0;
    overflow-wrap: anywhere;
    align-content: start;
  }
</style>
