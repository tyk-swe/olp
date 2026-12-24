<script lang="ts">
  import { createQuery } from '@tanstack/svelte-query';
  import QueryError from '#lib/components/QueryError.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import { routeQueries } from '#lib/domain/routes/api.js';
  import ExposurePanel from './ExposurePanel.svelte';
  let open = $state(false);
  let selected = $state('');
  const routes = createQuery(() => ({ ...routeQueries.all(), enabled: open }));
</script>

<details bind:open>
  <summary>Catalog disclosure settings</summary>
  <QueryError query={routes} retryLabel="Reload published routes" />
  <SelectField
    label="Published route"
    placeholder="Choose a published route"
    bind:value={selected}
    options={(routes.data ?? []).map((route) => ({ value: route.id, label: route.slug }))}
  />
  {#if selected}{#key selected}<ExposurePanel routeId={selected} />{/key}{/if}
</details>

<style>
  details {
    margin-top: var(--space);
    border-top: 1px solid var(--border-hairline);
  }
  summary {
    width: fit-content;
    min-height: var(--control-height-touch);
    align-content: center;
    font-weight: 500;
  }
  details :global(.form-field) {
    max-width: 28rem;
  }
</style>
