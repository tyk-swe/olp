<script lang="ts">
  import { onMount } from 'svelte';
  import { authLifecycle } from '#lib/session/lifecycle.js';
  import { errorMessage } from '#lib/management/http.js';
  import {
    sessionFilters,
    writeSessionFilters,
    type FilterScope,
    type SavedFilter
  } from './savedFilters';
  let {
    scope,
    search,
    apply
  }: { scope: FilterScope; search: string; apply: (search: string) => void } =
    $props();
  let session = $state('');
  let filters = $state<SavedFilter[]>([]);
  let name = $state('');
  let selected = $state('');
  let error = $state('');
  onMount(() =>
    authLifecycle.subscribe((snapshot) => {
      const next =
        snapshot.phase === 'authenticated' ? snapshot.sessionId || '' : '';
      if (next === session) return;
      session = next;
      selected = '';
      filters = [];
      if (session) {
        const result = sessionFilters(session, scope);
        if (!result.ok) error = 'Saved views are unavailable in this browser.';
        else filters = result.value;
      }
    })
  );

  function save(event: SubmitEvent) {
    event.preventDefault();
    const label = name.trim();
    const next = [
      ...filters.filter((entry) => entry.name !== label),
      { name: label, search }
    ];
    const result = writeSessionFilters(session, scope, next);
    if (!result.ok) {
      error = errorMessage(result.error);
      return;
    }
    filters = next;
    selected = label;
    name = error = '';
  }

  function remove() {
    const next = filters.filter((entry) => entry.name !== selected);
    const result = writeSessionFilters(session, scope, next);
    if (!result.ok) {
      error = errorMessage(result.error);
      return;
    }
    filters = next;
    selected = error = '';
  }
</script>

<details class="saved-views">
  <summary class="button button-secondary">Saved views</summary>
  <div class="card panel">
    <p class="section-help">
      Save the current filters for this sign-in session and browser tab. A new
      session starts with no saved views.
    </p>
    <div class="filter-bar">
      <label class="form-field">
        Saved view<select aria-label="Saved view" bind:value={selected}>
          <option value="">
            Choose a view
          </option>{#each filters as filter (filter.name)}<option
              value={filter.name}
            >
              {filter.name}
            </option>{/each}
        </select>
      </label>
      <button
        class="button button-secondary"
        type="button"
        disabled={!selected || !session}
        onclick={() => {
          const view = filters.find((entry) => entry.name === selected);
          if (view) apply(view.search);
        }}
      >
        Apply view
      </button>
      <button
        class="button button-quiet"
        type="button"
        disabled={!selected || !session}
        onclick={remove}
      >
        Delete view
      </button>
    </div>
    <form class="filter-bar" onsubmit={save}>
      <label class="form-field">
        View name<input
          bind:value={name}
          maxlength="60"
          required
          disabled={!session}
        />
      </label><button class="button button-secondary" disabled={!session}>
        Save current filters
      </button>
    </form>
    {#if error}<p class="inline-problem" role="alert">{error}</p>{/if}
  </div>
</details>

<style>
  .saved-views {
    min-width: 0;
  }
  .saved-views[open] {
    flex: 1 1 100%;
  }
  .panel {
    display: grid;
    gap: var(--space);
    margin-top: var(--space-tight);
    padding: var(--pad-card);
  }
  .panel .filter-bar {
    margin-top: 0;
  }
  .form-field {
    flex: 0 1 18rem;
  }
</style>
