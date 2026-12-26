<script lang="ts">
  import Advanced from '#lib/components/Advanced.svelte';
  import CommandSnippet from '#lib/components/CommandSnippet.svelte';
  import Button from '#lib/components/Button.svelte';
  import StatusBadge from '#lib/components/StatusBadge.svelte';
  import ProviderSummary from './ProviderSummary.svelte';
  import type { Build, RegistryItem } from './api.js';
  import type { Snippet } from 'svelte';

  let {
    term,
    items,
    builds,
    install,
    installing,
    account
  }: {
    term: string;
    items: RegistryItem[];
    builds: Build[];
    install?: (item: RegistryItem) => void;
    installing?: string;
    account: Snippet<[Build]>;
  } = $props();
  const matches = $derived(
    items.filter((item) =>
      [item.package, item.name, item.description, ...item.providers, ...item.auth_types, ...item.suggested_origins]
        .join(' ')
        .toLowerCase()
        .includes(term)
    )
  );
</script>

<section aria-label="Magpie community providers">
  {#each matches as item (item.package)}
    {@const installed = builds.find((build) => build.community_package === item.package)}
    <article>
      <ProviderSummary name={item.name} description={item.description}>
        {item.providers.join(', ')} · {item.package}
      </ProviderSummary>
      {#if installed}
        <StatusBadge label={`Installed ${installed.manifest.version}`.trim()} tone="success" />
        {@render account(installed)}
      {:else if install}
        <Button small disabled={!!installing} srContext={item.name} onclick={() => install?.(item)}>
          {installing === item.source ? 'Installing…' : 'Install'}
        </Button>
      {:else}
        <div class="cli">
          <Advanced label="Install with CLI">
            {#if item.suggested_origins.length}<small>
                Suggested origins · {item.suggested_origins.join(', ')}
              </small>{/if}
            <CommandSnippet value={`olp-runner stage --source ${item.source} --dir DIR`} />
          </Advanced>
        </div>
      {/if}
    </article>
  {:else}
    <p class="section-help">No matching providers.</p>
  {/each}
</section>

<style>
  article {
    display: flex;
    align-items: center;
    flex-wrap: wrap;
    gap: 0.75rem;
    padding-block: 0.875rem;
    border-bottom: 1px solid var(--border-hairline);
    overflow-wrap: anywhere;
  }
  .cli {
    flex: 1 1 18rem;
    min-width: 0;
  }
</style>
