<script lang="ts">
  import { goto } from '$app/navigation';
  import { onMount } from 'svelte';
  import NavIcon from '#lib/components/NavIcon.svelte';
  import { toasts } from '#lib/components/toasts.svelte.js';
  import type { PaletteEntry } from '#lib/shell/navigation.js';

  let { entries, onClose }: { entries: readonly PaletteEntry[]; onClose: () => void } = $props();

  const id = $props.id();
  let dialog: HTMLDialogElement;
  let query = $state('');
  let cursor = $state(0);

  const matches = $derived.by(() => {
    const words = query.toLowerCase().split(/\s+/).filter(Boolean);
    return entries.filter((entry) => {
      const haystack = `${entry.group} ${entry.label}`.toLowerCase();
      return words.every((word) => haystack.includes(word));
    });
  });
  const groups = $derived(
    [...new Set(matches.map((entry) => entry.group))].map((group) => ({
      group,
      entries: matches.filter((entry) => entry.group === group)
    }))
  );
  const selected = $derived(matches[Math.min(cursor, matches.length - 1)]);

  onMount(() => {
    const opener = document.activeElement;
    dialog.showModal();
    toasts.promote();
    return () => {
      if (opener instanceof HTMLElement && opener.isConnected) opener.focus();
    };
  });

  function choose(entry: PaletteEntry | undefined) {
    if (!entry) return;
    dialog.close();
    // eslint-disable-next-line svelte/no-navigation-without-resolve -- navigation tree hrefs are built with resolve() in navigationTree.ts.
    void goto(entry.href);
  }

  function keydown(event: KeyboardEvent) {
    if (event.key === 'ArrowDown' || event.key === 'ArrowUp') {
      event.preventDefault();
      const step = event.key === 'ArrowDown' ? 1 : -1;
      cursor = (cursor + step + matches.length) % Math.max(matches.length, 1);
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
    <label class="sr-only" for="{id}-input">Search pages and actions</label>
    <input
      id="{id}-input"
      type="text"
      placeholder="Search pages and actions"
      role="combobox"
      aria-expanded={matches.length > 0}
      aria-controls={matches.length > 0 ? `${id}-list` : undefined}
      aria-activedescendant={selected ? `${id}-${matches.indexOf(selected)}` : undefined}
      autocomplete="off"
      spellcheck="false"
      bind:value={query}
      oninput={() => (cursor = 0)}
      onkeydown={keydown}
    />
  </div>
  {#if matches.length > 0}
    <div class="results" id="{id}-list" role="listbox" aria-label="Results">
      {#each groups as { group, entries: items } (group)}
        <div role="group" aria-label={group}>
          <p class="group" role="presentation">{group}</p>
          {#each items as entry (entry.href + entry.label)}
            {@const index = matches.indexOf(entry)}
            <!-- svelte-ignore a11y_click_events_have_key_events (The combobox input owns keyboard selection through aria-activedescendant.) -->
            <div
              id="{id}-{index}"
              class="option"
              class:selected={entry === selected}
              role="option"
              tabindex="-1"
              aria-selected={entry === selected}
              onclick={() => choose(entry)}
              onpointermove={() => (cursor = index)}
            >
              <NavIcon name={entry.group === 'Create' ? 'plus' : entry.icon} size={16} />
              <span>{entry.label}</span>
            </div>
          {/each}
        </div>
      {/each}
    </div>
  {/if}
  <p
    class:sr-only={matches.length > 0}
    class:none={matches.length === 0}
    class:muted={matches.length === 0}
    role="status"
    aria-live="polite"
    aria-atomic="true"
  >
    {#if matches.length === 0}
      Nothing matches “{query}”
    {:else}
      {matches.length} {matches.length === 1 ? 'result' : 'results'}
    {/if}
  </p>
  <footer class="hints" aria-hidden="true">
    <span><kbd>↑</kbd><kbd>↓</kbd> Navigate</span>
    <span><kbd>↵</kbd> Open</span>
    <span><kbd>Esc</kbd> Close</span>
  </footer>
</dialog>

<style>
  .palette {
    width: min(36rem, calc(100vw - 2rem));
    max-height: min(32rem, calc(100dvh - 6rem));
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
    padding: 0 1.125rem;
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
    min-height: 3.5rem;
    flex: 1;
    padding: 0;
    color: var(--foreground);
    font-size: var(--text-body);
  }
  input:focus-visible {
    border-color: transparent;
    outline: none;
  }
  .results {
    min-height: 0;
    flex: 1;
    overflow-y: auto;
    overscroll-behavior: contain;
    padding: 0.375rem;
  }
  .hints {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 0.5rem 1rem;
    padding: 0.625rem 1.125rem;
    border-top: 1px solid var(--border-hairline);
    color: var(--foreground-subtle);
    font-size: var(--text-caption);
  }
  .hints span {
    display: inline-flex;
    align-items: center;
    gap: 0.25rem;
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
    padding: 0 0.75rem;
    color: var(--foreground-subtle);
    font-size: var(--text-caption);
    font-weight: 500;
  }
  .option {
    display: flex;
    min-height: 2.5rem;
    align-items: center;
    gap: 0.625rem;
    padding: 0 0.75rem;
    border-radius: var(--radius-field);
    color: var(--foreground-muted);
    font-size: var(--text-body-sm);
    cursor: pointer;
  }
  .option.selected {
    background: color-mix(in srgb, var(--foreground) 8%, transparent);
    color: var(--foreground);
  }
  .none {
    padding: 1.5rem 0.75rem;
    text-align: center;
    overflow-wrap: anywhere;
  }
  @media (pointer: coarse) {
    .option {
      min-height: var(--control-height-touch);
    }
  }
  @media (forced-colors: active) {
    .field:focus-within,
    .option.selected {
      outline: 2px solid Highlight;
      outline-offset: -2px;
    }
  }
</style>
