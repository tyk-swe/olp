<script lang="ts">
  import Advanced from '#lib/components/Advanced.svelte';
  import type { ApiKey } from '#lib/domain/api-keys/api.js';
  import type { CodeAccount, CodeRoute } from './api';
  import { diagnosticSections, type CodeDiagnosticsKind } from './sections';

  let {
    filterForm = $bindable(),
    section,
    kind,
    routes = [],
    accounts = [],
    keys = [],
    onApply,
    onClear
  }: {
    filterForm: {
      attempt: string;
      route: string;
      key: string;
      account: string;
      binding: string;
      endUser: string;
    };
    section: (typeof diagnosticSections)[CodeDiagnosticsKind];
    kind: CodeDiagnosticsKind;
    routes?: readonly CodeRoute[];
    accounts?: readonly CodeAccount[];
    keys?: readonly ApiKey[];
    onApply: (event: SubmitEvent) => void;
    onClear: () => void;
  } = $props();

  const hasIdFilters = $derived(
    kind === 'attempts' || section.filters.binding || section.filters.endUser
  );
  const hasActiveIdFilter = $derived(
    !!filterForm.attempt || !!filterForm.binding || !!filterForm.endUser
  );
</script>

{#if section.filters.route || section.filters.key}
  <form class="filters" onsubmit={onApply}>
    <div class="filter-bar">
      {#if section.filters.route}
        <div class="form-field">
          <label for="code-filter-route">Route</label>
          <select id="code-filter-route" bind:value={filterForm.route}>
            <option value="">All routes</option>
            {#each routes as route (route.id)}
              <option value={route.id}>/code/{route.slug}</option>
            {/each}
          </select>
        </div>
      {/if}
      {#if section.filters.key}
        <div class="form-field">
          <label for="code-filter-key">API key</label>
          <select id="code-filter-key" bind:value={filterForm.key}>
            <option value="">All keys</option>
            {#each keys as key (key.id)}
              <option value={key.id}>{key.name}</option>
            {/each}
          </select>
        </div>
      {/if}
      {#if section.filters.account}
        <div class="form-field">
          <label for="code-filter-account">Account</label>
          <select id="code-filter-account" bind:value={filterForm.account}>
            <option value="">All accounts</option>
            {#each accounts as account (account.id)}
              <option value={account.id}>{account.name}</option>
            {/each}
          </select>
        </div>
      {/if}
      <button class="button button-secondary button-sm" type="submit">
        Apply
      </button>
      <button
        class="button button-quiet button-sm"
        type="button"
        onclick={onClear}
      >
        Clear
      </button>
    </div>

    {#if hasIdFilters}
      <Advanced label="Filter by ID" open={hasActiveIdFilter}>
        <div class="id-grid">
          {#if kind === 'attempts'}
            <div class="form-field">
              <label for="code-filter-attempt">Attempt ID</label>
              <input
                id="code-filter-attempt"
                bind:value={filterForm.attempt}
                placeholder="UUID"
              />
            </div>
          {/if}
          {#if section.filters.binding}
            <div class="form-field">
              <label for="code-filter-binding">Binding ID</label>
              <input
                id="code-filter-binding"
                bind:value={filterForm.binding}
                placeholder="UUID"
              />
            </div>
          {/if}
          {#if section.filters.endUser}
            <div class="form-field">
              <label for="code-filter-end-user">End-user digest</label>
              <input
                id="code-filter-end-user"
                bind:value={filterForm.endUser}
                placeholder="64-char hex or unidentified"
                pattern={'([0-9a-f]{64}|unidentified)'}
              />
            </div>
          {/if}
        </div>
      </Advanced>
    {/if}
  </form>
{/if}

<style>
  .filters {
    display: grid;
    gap: 0.75rem;
  }

  .filter-bar {
    margin-top: 0;
  }

  .form-field {
    flex: 1 1 11rem;
  }

  .id-grid {
    display: grid;
    grid-template-columns: repeat(auto-fit, minmax(14rem, 1fr));
    gap: 0.75rem;
  }
</style>
