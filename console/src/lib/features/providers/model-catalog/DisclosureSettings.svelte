<script lang="ts">
  import { createQuery } from '@tanstack/svelte-query';
  import Callout from '#lib/components/Callout.svelte';
  import { routeQueries } from '#lib/domain/routes/queries.js';
  import { errorMessage } from '#lib/management/http.js';
  import ExposurePanel from './ExposurePanel.svelte';
  let open = $state(false);
  let selected = $state('');
  const routes = createQuery(() => ({
    ...routeQueries.all(),
    enabled: open
  }));
</script>

<details bind:open>
  <summary>Catalog disclosure settings</summary>
  {#if routes.isError}<Callout tone="danger">
      {errorMessage(routes.error)}
      {#snippet actions()}<button
          class="button button-secondary button-sm"
          type="button"
          onclick={() => routes.refetch()}
        >
          Reload published routes
        </button>{/snippet}
    </Callout>{/if}
  <label class="form-field">
    Published route<select aria-label="Published route" bind:value={selected}>
      <option value="">
        Choose a published route
      </option>{#each routes.data ?? [] as route (route.id)}<option
          value={route.id}
        >
          {route.slug}
        </option>{/each}
    </select>
  </label>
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
  label {
    max-width: 28rem;
  }
</style>
