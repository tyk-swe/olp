<script lang="ts">
  import { tick } from 'svelte';
  import Button from '#lib/components/Button.svelte';
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import NavIcon from '#lib/components/NavIcon.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import { focusAfterRemoval } from '#lib/a11y/focusHandoff.js';
  import { OVERVIEW } from '#lib/shell/navigationTree.js';
  import {
    addBookmark,
    installationOrigin,
    removeBookmark,
    storedBookmarks,
    type InstallationBookmark
  } from './installations';

  let {
    name,
    navigate = (url: string) => window.location.assign(url)
  }: { name: string; navigate?: (url: string) => void } = $props();
  const id = $props.id();
  let bookmarks = $state<InstallationBookmark[]>([]);
  let origin = $state('');
  let selectedOrigin = $state('');
  let bookmarkName = $state('');
  let bookmarkURL = $state('');
  let error = $state('');
  let panel = $state<HTMLDivElement>();

  const choices = $derived([
    { value: origin, label: `${name} (current)` },
    ...bookmarks
      .filter((entry) => entry.origin !== origin)
      .map((entry) => ({ value: entry.origin, label: `${entry.name} (${entry.origin})` }))
  ]);

  let open = $state(false);
  function readBookmarks() {
    error = '';
    origin = window.location.origin;
    selectedOrigin = origin;
    const stored = storedBookmarks(() => window.localStorage);
    if (!stored.ok) {
      error = 'Installation bookmarks are unavailable in this browser.';
      return;
    }
    bookmarks = stored.value;
  }

  function add(event: SubmitEvent) {
    event.preventDefault();
    error = '';
    const result = addBookmark(() => window.localStorage, bookmarks, bookmarkName, bookmarkURL);
    if (!result.ok) {
      error = result.formError ?? 'The installation bookmark could not be saved.';
      return;
    }
    bookmarks = result.value;
    bookmarkName = bookmarkURL = '';
  }

  function remove(target: string, index: number, originEl?: Element | null) {
    const result = removeBookmark(() => window.localStorage, bookmarks, target);
    if (!result.ok) {
      error = result.formError ?? 'The installation bookmark could not be removed.';
      return;
    }
    bookmarks = result.value;
    if (selectedOrigin === target) selectedOrigin = origin;
    error = '';
    void focusAfterRemoval({
      index,
      origin: originEl,
      container: () => panel,
      getItems: () => panel?.querySelectorAll<HTMLButtonElement>('[data-remove-bookmark]'),
      fallback: ['[data-add-bookmark-form] input', '[data-add-bookmark-form] button[type="submit"]']
    });
  }

  async function place(event: ToggleEvent) {
    open = event.newState === 'open';
    if (!open) return;
    readBookmarks();
    await tick();
    if (!panel || !open) return;
    const anchor = panel.ownerDocument.getElementById(`${id}-trigger`)?.getBoundingClientRect();
    if (!anchor) return;
    const rightmost = innerWidth - panel.offsetWidth - 8;
    panel.style.left = `${Math.max(8, Math.min(anchor.left, rightmost))}px`;
    panel.style.top = `${anchor.bottom + 4}px`;
  }

  function submitSwitch(event: SubmitEvent) {
    event.preventDefault();
    switchTo(selectedOrigin);
  }

  function switchTo(target: string) {
    if (target === origin) return;
    const next = installationOrigin(target);
    if (!next.ok) {
      error = next.formError ?? 'This installation bookmark is invalid.';
      return;
    }
    navigate(next.value + OVERVIEW.href);
  }
</script>

<div class="installation-switcher">
  <Button
    id="{id}-trigger"
    class="trigger"
    variant="quiet"
    small
    popovertarget="{id}-installations"
    aria-label={`Choose installation: ${name}`}
    title={`Manage installations: ${name}`}
  >
    <span class="name">{name}</span>
    <NavIcon name="chevron" size={14} />
  </Button>
  <div bind:this={panel} id="{id}-installations" class="switcher-menu popover-surface" popover="auto" ontoggle={place}>
    {#if open}
      <form onsubmit={submitSwitch}>
        <SelectField
          label="Installation"
          aria-label="Switch installation"
          bind:value={selectedOrigin}
          options={choices}
        />
        <Button type="submit" disabled={selectedOrigin === origin || choices.length <= 1}>Switch</Button>
      </form>
      <form data-add-bookmark-form onsubmit={add}>
        <InputField label="Bookmark name" bind:value={bookmarkName} maxlength={100} required />
        <InputField
          label="Installation origin"
          bind:value={bookmarkURL}
          type="url"
          maxlength={2048}
          placeholder="https://gateway.example.com"
          required
        />
        <Button type="submit">Add bookmark</Button>
      </form>
      {#each bookmarks as entry, index (entry.origin)}
        <div class="bookmark">
          <span>{entry.name}</span>
          <Button
            variant="quiet"
            small
            data-remove-bookmark
            aria-label={`Remove ${entry.name} bookmark`}
            onclick={(event) => remove(entry.origin, index, event.currentTarget)}
          >
            Remove
          </Button>
        </div>
      {/each}
      <FormErrorSummary message={error} flush />{/if}
  </div>
</div>

<style>
  .installation-switcher {
    display: contents;
  }
  .installation-switcher :global(.trigger) {
    min-width: 0;
    justify-content: flex-start;
    gap: 0.25rem;
    padding-inline: 0.5rem;
    color: var(--foreground);
  }
  .name {
    min-width: 0;
    font-weight: 600;
    font-size: var(--text-body-sm);
    letter-spacing: -0.015em;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }
  .installation-switcher :global(.trigger .icon) {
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
</style>
