<script lang="ts">
  import { createQuery } from '@tanstack/svelte-query';
  import Button from '#lib/components/Button.svelte';
  import FormDialog from '#lib/components/FormDialog.svelte';
  import InlineQueryError from '#lib/components/InlineQueryError.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import Skeleton from '#lib/components/Skeleton.svelte';
  import StatusBadge from '#lib/components/StatusBadge.svelte';
  import { agentQueries } from '#lib/features/agents/queries.js';
  import type { MCPServerCatalogEntry } from './serverApi.js';
  import { transportLabels } from './serverDraft.js';

  const authLabels: Record<MCPServerCatalogEntry['auth_mode'], string> = {
    oauth: 'OAuth',
    bearer: 'Bearer',
    none: 'No auth'
  };

  let {
    onSelect,
    onImportJson,
    onClose
  }: { onSelect: (entry: MCPServerCatalogEntry) => void; onImportJson: () => void; onClose: () => void } = $props();

  const catalog = createQuery(() => ({ ...agentQueries.serverCatalog(), notifyOnChangeProps: 'all' }));

  let search = $state('');
  let selectedCategory = $state('All');

  const items = $derived(catalog.data?.items ?? []);
  const categories = $derived.by(() => {
    const unique: string[] = [];
    for (const item of items) {
      if (!unique.includes(item.category)) unique.push(item.category);
    }
    return ['All', ...unique];
  });

  const filtered = $derived.by(() => {
    const query = search.trim().toLowerCase();
    return items.filter((entry) => {
      if (selectedCategory !== 'All' && entry.category !== selectedCategory) return false;
      if (!query) return true;
      return (
        entry.display_name.toLowerCase().includes(query) ||
        entry.description.toLowerCase().includes(query) ||
        entry.category.toLowerCase().includes(query) ||
        entry.slug.toLowerCase().includes(query)
      );
    });
  });

  const isFiltered = $derived(search.trim().length > 0 || selectedCategory !== 'All');
  const statusText = $derived(
    catalog.isPending || catalog.isError
      ? ''
      : `${filtered.length} ${filtered.length === 1 ? 'server template' : 'server templates'} shown`
  );
</script>

<FormDialog
  title="MCP server catalog"
  placement="side"
  size="wide"
  dismissOnBackdrop
  busy={false}
  dirty={false}
  {onClose}
>
  <div class="catalog-drawer">
    <div class="catalog-controls">
      <InputField
        label="Search servers by name or category"
        type="search"
        placeholder="Search servers by name or category..."
        bind:value={search}
      />
      <div class="catalog-filter-row">
        <fieldset class="category-chips">
          <legend class="sr-only">Category filters</legend>
          {#each categories as category (category)}
            <button
              type="button"
              class="category-chip"
              class:active={selectedCategory === category}
              aria-pressed={selectedCategory === category}
              onclick={() => {
                selectedCategory = category;
              }}
            >
              {category}
            </button>
          {/each}
        </fieldset>
        <button type="button" class="import-link" onclick={onImportJson}>Import mcp.json instead</button>
      </div>
    </div>

    <p class="sr-only" role="status" aria-live="polite">{statusText}</p>

    {#if catalog.isPending}
      <Skeleton label="Loading MCP server catalog…" rows={6} />
    {:else if catalog.isError}
      <InlineQueryError query={catalog} />
    {:else if filtered.length === 0}
      <div class="catalog-empty">
        <p>No catalog templates match your current filter.</p>
        {#if isFiltered}
          <Button
            variant="secondary"
            small
            onclick={() => {
              search = '';
              selectedCategory = 'All';
            }}
          >
            Clear filters
          </Button>
        {/if}
      </div>
    {:else}
      <div class="catalog-grid">
        {#each filtered as entry (entry.slug)}
          <article class="catalog-card">
            <div class="card-body">
              <h3>{entry.display_name}</h3>
              <p class="card-description">{entry.description}</p>
              <div class="card-badges">
                <StatusBadge label={transportLabels[entry.transport]} />
                <StatusBadge label={authLabels[entry.auth_mode]} />
              </div>
            </div>
            <div class="card-footer">
              <a class="docs-link" href={entry.documentation_url} target="_blank" rel="noopener noreferrer">
                Docs<span class="sr-only"> for {entry.display_name}</span>
              </a>
              <Button variant="secondary" small srContext={entry.display_name} onclick={() => onSelect(entry)}>
                Use template
              </Button>
            </div>
          </article>
        {/each}
      </div>
    {/if}
  </div>
</FormDialog>

<style>
  .catalog-drawer {
    display: flex;
    flex-direction: column;
    gap: 1.25rem;
  }

  .catalog-controls {
    display: flex;
    flex-direction: column;
    gap: 0.75rem;
    padding-bottom: 1rem;
    border-bottom: 1px solid var(--border);
  }

  .catalog-filter-row {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    justify-content: space-between;
    gap: 0.5rem 0.75rem;
  }

  .category-chips {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 0.375rem;
    margin: 0;
    padding: 0;
    border: 0;
  }

  .category-chip {
    min-height: var(--control-height-sm);
    padding: 0.25rem 0.625rem;
    border: 1px solid var(--border);
    border-radius: var(--radius-field);
    background: var(--surface-subtle);
    color: var(--foreground);
    font-size: var(--text-caption);
    font-weight: 500;
    cursor: pointer;
    transition:
      background-color var(--duration-press) var(--ease-out),
      border-color var(--duration-press) var(--ease-out),
      color var(--duration-press) var(--ease-out);
  }

  .category-chip:hover {
    background: var(--surface-hover);
  }

  .category-chip.active {
    border-color: var(--primary);
    background: var(--primary);
    color: var(--primary-foreground);
  }

  .import-link {
    padding: 0.25rem 0;
    border: 0;
    background: transparent;
    color: var(--foreground-muted);
    font-size: var(--text-caption);
    font-weight: 500;
    text-decoration: underline;
    text-underline-offset: 2px;
    cursor: pointer;
  }

  .import-link:hover {
    color: var(--foreground);
  }

  .catalog-grid {
    display: grid;
    grid-template-columns: repeat(2, minmax(0, 1fr));
    gap: 0.875rem;
  }

  .catalog-card {
    display: flex;
    flex-direction: column;
    justify-content: space-between;
    gap: 0.875rem;
    padding: 1rem;
    border: 1px solid var(--border);
    border-radius: var(--radius-card);
    background: var(--surface);
    transition: border-color var(--duration-press) var(--ease-out);
  }

  .catalog-card:hover {
    border-color: var(--border-strong);
  }

  .card-body {
    display: flex;
    flex-direction: column;
    gap: 0.375rem;
  }

  .card-body h3 {
    margin: 0;
    font-size: var(--text-body);
    font-weight: 600;
    color: var(--foreground);
  }

  .card-description {
    margin: 0;
    color: var(--foreground-muted);
    font-size: var(--text-control-sm);
    line-height: 1.45;
  }

  .card-badges {
    display: flex;
    flex-wrap: wrap;
    gap: 0.375rem;
    margin-top: 0.25rem;
  }

  .card-footer {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 0.5rem;
    padding-top: 0.625rem;
    border-top: 1px solid var(--border-hairline);
  }

  .docs-link {
    color: var(--foreground-muted);
    font-size: var(--text-caption);
    font-weight: 500;
    text-decoration: underline;
    text-underline-offset: 2px;
  }

  .docs-link:hover {
    color: var(--foreground);
  }

  .catalog-empty {
    display: flex;
    flex-direction: column;
    align-items: center;
    gap: 0.75rem;
    padding: 2rem 1rem;
    border: 1px dashed var(--border);
    border-radius: var(--radius-card);
    color: var(--foreground-muted);
    text-align: center;
  }

  .catalog-empty p {
    margin: 0;
  }

  @media (max-width: 36rem) {
    .catalog-grid {
      grid-template-columns: 1fr;
    }
  }
</style>
