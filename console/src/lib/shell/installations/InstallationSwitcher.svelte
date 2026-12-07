<script lang="ts">
  import { onMount } from 'svelte';
  import NavIcon from '#lib/components/NavIcon.svelte';
  import { OVERVIEW } from '#lib/shell/navigation-tree/pinned.js';
  import {
    addBookmark,
    bookmarkOrigin,
    removeBookmark,
    storedBookmarks,
    type InstallationBookmark
  } from './installations';
  let { name }: { name: string } = $props();
  const id = $props.id();
  let bookmarks = $state<InstallationBookmark[]>([]);
  let origin = $state('');
  let bookmarkName = $state('');
  let bookmarkURL = $state('');
  let error = $state('');
  let trigger: HTMLButtonElement;
  let panel: HTMLDivElement;
  onMount(() => {
    origin = window.location.origin;
    const stored = storedBookmarks(() => window.localStorage, origin);
    if (!stored.ok) {
      error = 'Installation bookmarks are unavailable in this browser.';
      return;
    }
    bookmarks = stored.value;
  });

  function add(event: SubmitEvent) {
    event.preventDefault();
    error = '';
    const result = addBookmark(
      () => window.localStorage,
      origin,
      bookmarks,
      bookmarkName,
      bookmarkURL
    );
    if (!result.ok) {
      error =
        result.formError ?? 'The installation bookmark could not be saved.';
      return;
    }
    bookmarks = result.value;
    bookmarkName = bookmarkURL = '';
  }

  function remove(target: string) {
    const result = removeBookmark(() => window.localStorage, bookmarks, target);
    if (!result.ok) {
      error =
        result.formError ?? 'The installation bookmark could not be removed.';
      return;
    }
    bookmarks = result.value;
    error = '';
  }

  function place(event: ToggleEvent) {
    if (event.newState !== 'open') return;
    const anchor = trigger.getBoundingClientRect();
    const rightmost = innerWidth - panel.offsetWidth - 8;
    panel.style.left = `${Math.max(8, Math.min(anchor.left, rightmost))}px`;
    panel.style.top = `${anchor.bottom + 4}px`;
  }

  function switchTo(target: string) {
    if (target === origin) return;
    const next = bookmarkOrigin(target, origin, bookmarks);
    if (!next.ok) {
      error = next.formError ?? 'This installation bookmark is invalid.';
      return;
    }
    window.location.assign(next.value + OVERVIEW.href);
  }
</script>

<button
  bind:this={trigger}
  class="button button-quiet button-sm trigger"
  type="button"
  popovertarget="{id}-installations"
  aria-label={`Choose installation: ${name}`}
  title={`Manage installations: ${name}`}
>
  <span class="name">{name}</span>
  <NavIcon name="chevron" size={14} />
</button>
<div
  bind:this={panel}
  id="{id}-installations"
  class="switcher-menu popover-surface"
  popover="auto"
  ontoggle={place}
>
  <div class="form-field">
    <label for="{id}-current">Installation</label>
    <select
      id="{id}-current"
      aria-label="Switch installation"
      value={origin}
      onchange={(event) => switchTo(event.currentTarget.value)}
    >
      <option value={origin}>{name} (current)</option>
      {#each bookmarks.filter((entry) => entry.origin !== origin) as entry (entry.origin)}<option
          value={entry.origin}
        >
          {entry.name} ({entry.origin})
        </option>{/each}
    </select>
  </div>
  <p class="muted">
    Switching opens that installation with its own session. Bookmarks contain
    names and origins, while keys and data stay separate.
  </p>
  <form onsubmit={add}>
    <div class="form-field">
      <label for="{id}-name">Bookmark name</label>
      <input
        id="{id}-name"
        bind:value={bookmarkName}
        maxlength="100"
        required
      />
    </div>
    <div class="form-field">
      <label for="{id}-origin">Installation origin</label>
      <input
        id="{id}-origin"
        bind:value={bookmarkURL}
        type="url"
        maxlength="2048"
        placeholder="https://gateway.example.com"
        required
      />
    </div>
    <button class="button button-secondary">Add bookmark</button>
  </form>
  {#each bookmarks as entry (entry.origin)}<div class="bookmark">
      <span>{entry.name}</span><button
        class="button button-quiet button-sm"
        type="button"
        aria-label={`Remove ${entry.name} bookmark`}
        onclick={() => remove(entry.origin)}
      >
        Remove
      </button>
    </div>{/each}
  {#if error}<p class="inline-problem" role="alert">{error}</p>{/if}
</div>

<style>
  .trigger {
    min-width: 0;
    justify-content: flex-start;
    gap: 0.25rem;
    padding-inline: 0.5rem;
    color: var(--foreground);
  }
  .name {
    min-width: 0;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }
  .trigger :global(.icon) {
    flex: none;
    color: var(--foreground-subtle);
  }
  .switcher-menu {
    position: fixed;
    inset: auto;
    width: min(20rem, calc(100vw - 1rem));
    max-height: calc(100dvh - 5rem);
    margin: 0;
    padding: 1rem;
    overflow-y: auto;
    transform-origin: top left;
  }
  .switcher-menu:popover-open {
    display: grid;
    gap: 0.75rem;
  }
  form {
    display: grid;
    gap: 0.75rem;
  }
  .bookmark {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 0.5rem;
  }
  .bookmark > span {
    min-width: 0;
    flex: 1;
    overflow-wrap: anywhere;
  }
  .switcher-menu > .inline-problem {
    margin: 0;
  }
</style>
