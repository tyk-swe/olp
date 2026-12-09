<script lang="ts">
  import { onMount } from 'svelte';
  import Button from '#lib/components/Button.svelte';
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import { authLifecycle } from '#lib/session/lifecycle.js';
  import { errorMessage } from '#lib/management/http.js';
  import { sessionFilters, writeSessionFilters, type FilterScope, type SavedFilter } from './savedFilters';
  let { scope, search, apply }: { scope: FilterScope; search: string; apply: (search: string) => void } = $props();
  let session = $state('');
  let filters = $state<SavedFilter[]>([]);
  let name = $state('');
  let selected = $state('');
  let error = $state('');
  onMount(() =>
    authLifecycle.subscribe((snapshot) => {
      const next = snapshot.phase === 'authenticated' ? snapshot.sessionId || '' : '';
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
    const next = [...filters.filter((entry) => entry.name !== label), { name: label, search }];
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
  <div class="card panel stack">
    <p class="section-help">
      Save the current filters for this sign-in session and browser tab. A new session starts with no saved views.
    </p>
    <div class="filter-bar">
      <SelectField
        label="Saved view"
        placeholder="Choose a view"
        options={filters.map((filter) => ({ value: filter.name, label: filter.name }))}
        bind:value={selected}
      />
      <Button
        disabled={!selected || !session}
        onclick={() => {
          const view = filters.find((entry) => entry.name === selected);
          if (view) apply(view.search);
        }}
      >
        Apply view
      </Button>
      <Button variant="quiet" disabled={!selected || !session} onclick={remove}>Delete view</Button>
    </div>
    <form class="filter-bar" onsubmit={save}>
      <InputField label="View name" maxlength={60} required disabled={!session} bind:value={name} />
      <Button type="submit" disabled={!session}>Save current filters</Button>
    </form>
    <FormErrorSummary message={error} />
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
    margin-top: var(--space-tight);
    padding: var(--pad-card);
  }
  .panel .filter-bar {
    margin-top: 0;
  }
  .filter-bar :global(.form-field) {
    flex: 0 1 18rem;
  }
</style>
