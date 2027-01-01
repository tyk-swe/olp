<script lang="ts">
  import { goto } from '$app/navigation';
  import { onMount } from 'svelte';
  import type { EntityOption, EntitySourceResult } from '#lib/components/entityOptions.js';
  import type { IconName } from '#lib/components/icons.js';
  import InlineQueryError from '#lib/components/InlineQueryError.svelte';
  import NavIcon from '#lib/components/NavIcon.svelte';
  import { toasts } from '#lib/components/toasts.svelte.js';
  import { apiKeyOptions, projectOptions, providerOptions, routeIdOptions } from '#lib/domain/options.js';
  import { errorMessage } from '#lib/management/http.js';
  import { resolveEntityLink, type EntityKind } from '#lib/navigation/entityLinks.js';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import type { PaletteEntry } from '#lib/shell/navigation.js';

  type PaletteScope = 'all' | 'route' | 'provider' | 'api_key' | 'project' | 'pages';

  type DisplayItem = {
    readonly key: string;
    readonly label: string;
    readonly href: string;
    readonly group: string;
    readonly icon: IconName;
    readonly meta?: string;
    readonly monoLabel?: boolean;
    readonly monoMeta?: boolean;
  };

  let { entries, onClose }: { entries: readonly PaletteEntry[]; onClose: () => void } = $props();

  const id = $props.id();
  const role = useRole();
  let dialog: HTMLDialogElement;
  let inputEl: HTMLInputElement | undefined = $state();
  let query = $state('');
  let debouncedQuery = $state('');
  let scope = $state<PaletteScope>('all');
  let cursor = $state(0);

  const trimmedQuery = $derived(query.trim());
  const hasEntityQuery = $derived(trimmedQuery.replace(/\s+/g, '').length >= 2);
  const entitySearchReady = $derived(debouncedQuery.replace(/\s+/g, '').length >= 2);

  $effect(() => {
    const trimmed = query.trim();
    if (trimmed.replace(/\s+/g, '').length < 2) {
      debouncedQuery = '';
      return;
    }
    const timer = setTimeout(() => {
      debouncedQuery = trimmed;
    }, 150);
    return () => clearTimeout(timer);
  });

  const routesQuery = routeIdOptions({
    enabled: () => entitySearchReady && (scope === 'all' || scope === 'route'),
    search: () => debouncedQuery
  });
  const providersQuery = providerOptions({
    enabled: () => entitySearchReady && (scope === 'all' || scope === 'provider'),
    search: () => debouncedQuery
  });
  const apiKeysQuery = apiKeyOptions({
    enabled: () => entitySearchReady && (scope === 'all' || scope === 'api_key'),
    search: () => debouncedQuery
  });
  const projectsQuery = projectOptions({
    enabled: () => entitySearchReady && (scope === 'all' || scope === 'project'),
    search: () => debouncedQuery
  });

  const scopeChips = $derived.by(() => {
    const chips: { id: PaletteScope; label: string }[] = [{ id: 'all', label: 'All' }];
    if (routesQuery.isAllowed) chips.push({ id: 'route', label: 'Routes' });
    if (providersQuery.isAllowed) chips.push({ id: 'provider', label: 'Providers' });
    if (apiKeysQuery.isAllowed) chips.push({ id: 'api_key', label: 'API keys' });
    if (projectsQuery.isAllowed) chips.push({ id: 'project', label: 'Projects' });
    chips.push({ id: 'pages', label: 'Pages' });
    return chips;
  });

  function entityMatches(
    kind: Extract<EntityKind, 'route' | 'provider' | 'api_key' | 'project'>,
    source: EntitySourceResult,
    group: string,
    icon: IconName,
    options: { monoLabel?: boolean; monoMeta?: boolean } = {}
  ): DisplayItem[] {
    if (!entitySearchReady || !source.isAllowed || (scope !== 'all' && scope !== kind)) return [];
    const items = source.data ?? [];
    if (items.length === 0) return [];
    const words = debouncedQuery.toLowerCase().split(/\s+/).filter(Boolean);
    const filtered = source.serverFiltered
      ? items
      : items.filter((item: EntityOption) => {
          const haystack = `${item.label} ${item.detail ?? ''} ${item.value}`.toLowerCase();
          return words.every((word) => haystack.includes(word));
        });
    const results: DisplayItem[] = [];
    for (const item of filtered) {
      const link = resolveEntityLink(kind, item.value, role);
      if (!link) continue;
      results.push({
        key: `${kind}:${item.value}`,
        label: item.label,
        href: link.href,
        group,
        icon,
        meta: item.detail ?? item.value.slice(0, 8),
        monoLabel: options.monoLabel,
        monoMeta: options.monoMeta || !item.detail
      });
    }
    return results;
  }

  const liveMatches = $derived([
    ...entityMatches('route', routesQuery, 'Routes', 'route', { monoLabel: true }),
    ...entityMatches('provider', providersQuery, 'Providers', 'provider'),
    ...entityMatches('api_key', apiKeysQuery, 'API keys', 'key'),
    ...entityMatches('project', projectsQuery, 'Projects', 'folder', { monoMeta: true })
  ]);

  const staticMatches = $derived.by((): DisplayItem[] => {
    if (scope !== 'all' && scope !== 'pages') return [];
    const words = query.toLowerCase().split(/\s+/).filter(Boolean);
    const filtered = entries.filter((entry) => {
      const haystack = `${entry.group} ${entry.label}`.toLowerCase();
      return words.every((word) => haystack.includes(word));
    });
    const searching = trimmedQuery.length > 0;
    return filtered.map((entry) => ({
      key: `static:${entry.group}:${entry.href}:${entry.label}`,
      label: entry.label,
      href: entry.href,
      group: searching && entry.group !== 'Create' ? 'Pages' : entry.group,
      icon: entry.group === 'Create' ? 'plus' : entry.icon,
      meta: searching && entry.group !== 'Create' && entry.group !== 'Go to' ? entry.group : undefined
    }));
  });

  const matches = $derived([...liveMatches, ...staticMatches]);

  const groups = $derived.by(() => {
    const ordered: { group: string; entries: DisplayItem[] }[] = [];
    for (const entry of matches) {
      let bucket = ordered.find((item) => item.group === entry.group);
      if (!bucket) {
        bucket = { group: entry.group, entries: [] };
        ordered.push(bucket);
      }
      bucket.entries.push(entry);
    }
    return ordered;
  });

  type LabeledEntitySource = { readonly label: string; readonly source: EntitySourceResult };

  function formatCategoryList(labels: readonly string[]): string {
    if (labels.length <= 1) return labels[0] ?? '';
    if (labels.length === 2) return `${labels[0]} and ${labels[1]}`;
    return `${labels.slice(0, -1).join(', ')}, and ${labels[labels.length - 1]}`;
  }

  const activeEntitySources = $derived.by(() => {
    const sources: LabeledEntitySource[] = [];
    if ((scope === 'all' || scope === 'route') && routesQuery.isAllowed) {
      sources.push({ label: 'Routes', source: routesQuery });
    }
    if ((scope === 'all' || scope === 'provider') && providersQuery.isAllowed) {
      sources.push({ label: 'Providers', source: providersQuery });
    }
    if ((scope === 'all' || scope === 'api_key') && apiKeysQuery.isAllowed) {
      sources.push({ label: 'API keys', source: apiKeysQuery });
    }
    if ((scope === 'all' || scope === 'project') && projectsQuery.isAllowed) {
      sources.push({ label: 'Projects', source: projectsQuery });
    }
    return sources;
  });

  const searchingEntities = $derived(
    hasEntityQuery &&
      activeEntitySources.length > 0 &&
      (trimmedQuery !== debouncedQuery || activeEntitySources.some(({ source }) => Boolean(source.isFetching)))
  );

  const failedEntitySources = $derived(
    entitySearchReady && trimmedQuery === debouncedQuery
      ? activeEntitySources.filter(({ source }) => source.isError)
      : []
  );

  const entityErrorQuery = $derived({
    isError: failedEntitySources.length > 0,
    error: failedEntitySources[0]?.source.error,
    isFetching: failedEntitySources.some(({ source }) => Boolean(source.isFetching)),
    refetch: () => Promise.all(failedEntitySources.map(({ source }) => source.refetch()))
  });

  const entityErrorMessage = $derived.by(() => {
    const first = failedEntitySources[0];
    if (!first) return undefined;
    if (failedEntitySources.length === 1) {
      return `Could not search ${first.label}: ${errorMessage(first.source.error)}`;
    }
    return `Could not search ${formatCategoryList(failedEntitySources.map((entry) => entry.label))}.`;
  });

  const showEmptyStatus = $derived(matches.length === 0 && failedEntitySources.length === 0);

  const activeIndex = $derived(matches.length > 0 ? Math.min(cursor, matches.length - 1) : -1);
  const selected = $derived(activeIndex >= 0 ? matches[activeIndex] : undefined);
  const currentScopeLabel = $derived(scopeChips.find((chip) => chip.id === scope)?.label ?? 'entities');

  onMount(() => {
    const opener = document.activeElement;
    dialog.showModal();
    toasts.promote();
    return () => {
      if (opener instanceof HTMLElement && opener.isConnected) opener.focus();
    };
  });

  function choose(entry: DisplayItem | undefined) {
    if (!entry) return;
    dialog.close();
    // eslint-disable-next-line svelte/no-navigation-without-resolve -- navigation tree and entity link hrefs are built with resolve().
    void goto(entry.href);
  }

  function selectScope(nextScope: PaletteScope) {
    scope = nextScope;
    cursor = 0;
    inputEl?.focus();
  }

  function clearQuery() {
    query = '';
    debouncedQuery = '';
    cursor = 0;
    inputEl?.focus();
  }

  function keydown(event: KeyboardEvent) {
    if (event.key === 'ArrowDown' || event.key === 'ArrowUp') {
      event.preventDefault();
      const step = event.key === 'ArrowDown' ? 1 : -1;
      const base = activeIndex >= 0 ? activeIndex : 0;
      cursor = (base + step + matches.length) % Math.max(matches.length, 1);
      document.getElementById(`${id}-${cursor}`)?.scrollIntoView({ block: 'nearest' });
      return;
    }
    if (event.key === 'Enter') {
      event.preventDefault();
      choose(selected);
    }
  }
</script>

<dialog
  class="palette"
  bind:this={dialog}
  aria-label="Search the console"
  onclose={onClose}
  onclick={(event) => {
    if (event.target === dialog) dialog.close();
  }}
>
  <div class="field">
    <NavIcon name="search" size={18} />
    <label class="sr-only" for="{id}-input">Search routes, providers, keys, projects, or pages</label>
    <input
      bind:this={inputEl}
      id="{id}-input"
      type="text"
      placeholder="Search routes, providers, keys, projects, or pages"
      role="combobox"
      aria-expanded={matches.length > 0}
      aria-controls={matches.length > 0 ? `${id}-list` : undefined}
      aria-activedescendant={selected ? `${id}-${activeIndex}` : undefined}
      autocomplete="off"
      spellcheck="false"
      bind:value={query}
      oninput={() => (cursor = 0)}
      onkeydown={keydown}
    />
    {#if searchingEntities}
      <span class="searching-indicator" aria-hidden="true">
        <span class="searching-dot"></span>
        Searching…
      </span>
    {/if}
    {#if query.length > 0}
      <button type="button" class="clear-button" aria-label="Clear search" onclick={clearQuery}>
        <NavIcon name="close" size={15} />
      </button>
    {/if}
  </div>
  <div class="scopes" role="group" aria-label="Filter results by type">
    {#each scopeChips as chip (chip.id)}
      <button
        type="button"
        class="scope-chip"
        class:active={scope === chip.id}
        aria-pressed={scope === chip.id}
        onclick={() => selectScope(chip.id)}
      >
        {chip.label}
      </button>
    {/each}
  </div>
  {#if failedEntitySources.length > 0}
    <div class="query-error">
      <InlineQueryError query={entityErrorQuery} message={entityErrorMessage} />
    </div>
  {/if}
  {#if matches.length > 0}
    <div class="results" id="{id}-list" role="listbox" aria-label="Results">
      {#each groups as { group, entries: items } (group)}
        <div role="group" aria-label={group}>
          <p class="group" role="presentation">{group}</p>
          {#each items as entry (entry.key)}
            {@const index = matches.indexOf(entry)}
            <!-- svelte-ignore a11y_click_events_have_key_events (The combobox input owns keyboard selection through aria-activedescendant.) -->
            <div
              id="{id}-{index}"
              class="option"
              class:selected={entry === selected}
              class:active-option={entry === selected}
              role="option"
              tabindex="-1"
              aria-selected={entry === selected}
              onclick={() => choose(entry)}
              onpointermove={() => (cursor = index)}
            >
              <span class="option-main">
                <NavIcon name={entry.icon} size={16} />
                <span class="option-label" class:mono={entry.monoLabel}>{entry.label}</span>
              </span>
              {#if entry.meta}
                <span class="option-meta" class:mono={entry.monoMeta}>{entry.meta}</span>
              {/if}
            </div>
          {/each}
        </div>
      {/each}
    </div>
  {/if}
  <p
    class:sr-only={!showEmptyStatus}
    class:none={showEmptyStatus}
    class:muted={showEmptyStatus}
    role="status"
    aria-live="polite"
    aria-atomic="true"
  >
    {#if matches.length === 0}
      {#if searchingEntities}
        Searching…
      {:else if failedEntitySources.length > 0}
        <!-- Failed entity searches are announced by InlineQueryError's role="alert". -->
      {:else if !hasEntityQuery && scope !== 'all' && scope !== 'pages'}
        Type at least 2 characters to search {currentScopeLabel.toLowerCase()}
      {:else}
        Nothing matches “{query}”
      {/if}
    {:else}
      {matches.length} {matches.length === 1 ? 'result' : 'results'}
    {/if}
  </p>
  <footer class="hints" aria-hidden="true">
    <div class="hint-keys">
      <span><kbd>↑</kbd><kbd>↓</kbd> Navigate</span>
      <span><kbd>↵</kbd> Open</span>
      <span><kbd>Esc</kbd> Close</span>
    </div>
    <span class="result-count">
      {#if searchingEntities && matches.length === 0}
        Searching…
      {:else}
        {matches.length} {matches.length === 1 ? 'result' : 'results'}
      {/if}
    </span>
  </footer>
</dialog>

<style>
  .palette {
    width: min(36.25rem, calc(100vw - 2rem));
    max-height: min(34rem, calc(100dvh - 6rem));
    margin: 12dvh auto auto;
    padding: 0;
    overflow: hidden;
    border: 1px solid var(--border);
    border-radius: var(--radius-panel);
    background: var(--surface-raised);
    color: var(--foreground);
    box-shadow: var(--shadow-overlay);
  }
  .palette[open] {
    display: flex;
    flex-direction: column;
  }
  .palette::backdrop {
    background: var(--backdrop);
  }
  .field {
    display: flex;
    align-items: center;
    gap: 0.625rem;
    padding: 0 1rem;
    border-bottom: 1px solid var(--border-hairline);
    color: var(--foreground-muted);
  }
  .field:focus-within {
    border-bottom-color: var(--focus);
    border-radius: calc(var(--radius-panel) - 1px) calc(var(--radius-panel) - 1px) 0 0;
    outline: 2px solid var(--focus);
    outline-offset: -2px;
  }
  input {
    min-width: 0;
    min-height: 3.25rem;
    flex: 1;
    padding: 0;
    color: var(--foreground);
    font-size: var(--text-body-sm);
  }
  input:focus-visible {
    border-color: transparent;
    outline: none;
  }
  .searching-indicator {
    display: inline-flex;
    flex: none;
    align-items: center;
    gap: 0.375rem;
    color: var(--foreground-subtle);
    font-size: var(--text-caption);
  }
  .searching-dot {
    width: 0.375rem;
    height: 0.375rem;
    border-radius: 50%;
    background: var(--foreground-subtle);
    animation: palette-pulse 1s var(--ease-in-out) infinite;
  }
  @keyframes palette-pulse {
    0%,
    100% {
      opacity: 0.3;
    }
    50% {
      opacity: 1;
    }
  }
  .clear-button {
    display: inline-flex;
    width: 1.75rem;
    height: 1.75rem;
    flex: none;
    align-items: center;
    justify-content: center;
    border-radius: var(--radius-item);
    color: var(--foreground-subtle);
    cursor: pointer;
  }
  @media (hover: hover) {
    .clear-button:hover {
      background: var(--surface-hover);
      color: var(--foreground);
    }
  }
  .scopes {
    display: flex;
    flex-wrap: nowrap;
    align-items: center;
    gap: 0.375rem;
    padding: 0.625rem 1rem;
    overflow-x: auto;
    border-bottom: 1px solid var(--border-hairline);
    scrollbar-width: none;
  }
  .scope-chip {
    flex: none;
    padding: 0.25rem 0.625rem;
    border: 1px solid var(--border);
    border-radius: var(--radius-field);
    background: var(--surface);
    color: var(--foreground-muted);
    font-size: var(--text-caption);
    font-weight: 500;
    line-height: 1.25;
    cursor: pointer;
    transition:
      background var(--duration-press) var(--ease-out),
      border-color var(--duration-press) var(--ease-out),
      color var(--duration-press) var(--ease-out);
  }
  @media (hover: hover) {
    .scope-chip:hover {
      background: var(--surface-hover);
      color: var(--foreground);
    }
  }
  .scope-chip.active {
    border-color: var(--primary);
    background: var(--primary);
    color: var(--primary-foreground);
  }
  .query-error {
    flex: none;
    padding: 0.625rem 1rem;
  }
  .results {
    min-height: 0;
    flex: 1;
    overflow-y: auto;
    overscroll-behavior: contain;
    padding: 0.5rem;
  }
  .hints {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    justify-content: space-between;
    gap: 0.5rem 1rem;
    padding: 0.625rem 1rem;
    border-top: 1px solid var(--border-hairline);
    background: var(--surface-subtle);
    color: var(--foreground-subtle);
    font-size: var(--text-caption);
  }
  .hint-keys {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 0.5rem 1rem;
  }
  .hint-keys span {
    display: inline-flex;
    align-items: center;
    gap: 0.25rem;
  }
  .result-count {
    color: var(--foreground-subtle);
  }
  kbd {
    min-width: 1.375rem;
    padding: 0 0.375rem;
    border: 1px solid var(--border);
    border-radius: var(--radius-item);
    font-family: var(--font-sans);
    text-align: center;
  }
  .group {
    margin: 0.625rem 0 0.25rem;
    padding: 0 0.625rem;
    color: var(--foreground-subtle);
    font-size: 0.6875rem;
    font-weight: 600;
    letter-spacing: 0.05em;
    text-transform: uppercase;
  }
  .results > [role='group']:first-child .group {
    margin-top: 0.125rem;
  }
  .option {
    display: flex;
    min-height: 2.375rem;
    align-items: center;
    justify-content: space-between;
    gap: 0.75rem;
    padding: 0.375rem 0.625rem;
    border-radius: var(--radius-field);
    color: var(--foreground-muted);
    font-size: var(--text-body-sm);
    cursor: pointer;
  }
  .option-main {
    display: flex;
    min-width: 0;
    flex: 1;
    align-items: center;
    gap: 0.625rem;
  }
  .option-main :global(.icon) {
    flex: none;
  }
  .option-label {
    min-width: 0;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }
  .option-meta {
    flex: none;
    max-width: 40%;
    overflow: hidden;
    color: var(--foreground-subtle);
    font-size: var(--text-caption);
    text-overflow: ellipsis;
    white-space: nowrap;
  }
  .mono {
    font-family: var(--font-mono);
    font-size: var(--text-control-sm);
  }
  .option-meta.mono {
    font-size: var(--text-caption);
  }
  .option.selected {
    color: var(--foreground);
  }
  .option.selected .option-meta {
    color: var(--foreground-muted);
  }
  .none {
    padding: 1.5rem 0.75rem;
    text-align: center;
    overflow-wrap: anywhere;
  }
  @media (prefers-reduced-motion: reduce) {
    .searching-dot {
      animation: none;
    }
  }
  @media (pointer: coarse) {
    .option {
      min-height: var(--control-height-touch);
    }
  }
  @media (forced-colors: active) {
    .field:focus-within,
    .scope-chip.active {
      outline: 2px solid Highlight;
      outline-offset: -2px;
    }
  }
</style>
