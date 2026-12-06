<script lang="ts">
  import Callout from '#lib/components/Callout.svelte';
  import { notify } from '#lib/components/toasts.svelte.js';
  import { createQuery, useQueryClient } from '@tanstack/svelte-query';
  import { useAction } from '#lib/editing/action.svelte.js';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import { errorMessage } from '#lib/management/http.js';
  import { getExposure, putExposure } from './api';
  import { catalogKeys } from '#lib/domain/routes/catalogKeys.js';
  let { routeId }: { routeId: string } = $props();
  const access = useRole();
  const client = useQueryClient();
  const exposure = createQuery(() => ({
    queryKey: catalogKeys.exposure(routeId),
    queryFn: ({ signal }) => getExposure(routeId, signal)
  }));
  let exposed = $state(false);
  let etag = $state('');
  const action = useAction();
  $effect(() => {
    if (exposure.data && !etag) {
      exposed = exposure.data.expose_upstream_models;
      etag = exposure.data.etag;
    }
  });
  async function reload() {
    const result = await exposure.refetch();
    if (!result.isSuccess) return;
    exposed = result.data.expose_upstream_models;
    etag = result.data.etag;
    action.reset();
  }
  async function save(event: SubmitEvent) {
    event.preventDefault();
    await action.run(
      () => putExposure(routeId, { expose_upstream_models: exposed, etag }),
      async (result) => {
        client.setQueryData(catalogKeys.exposure(routeId), result);
        await client.invalidateQueries({
          queryKey: catalogKeys.root,
          predicate: (query) => query.queryKey[1] !== 'exposure'
        });
        etag = result.etag;
        notify('Catalog disclosure saved.');
      }
    );
  }
</script>

<section class="card stack-card" aria-label="Catalog disclosure">
  <h2>Catalog disclosure</h2>
  <p class="section-help">
    Catalogs show the public route name by default. Provider identities and
    endpoints remain private.
  </p>
  {#if exposure.isError}<Callout tone="danger">
      {errorMessage(exposure.error)}
    </Callout>{/if}
  {#if action.error}<Callout tone="danger">{action.error}</Callout>{/if}

  <form onsubmit={save}>
    <label class="check-field">
      <input
        type="checkbox"
        bind:checked={exposed}
        disabled={action.busy ||
          !etag ||
          !access.allows('PUT /api/v1/routes/{route_id}/catalog')}
      /> Disclose upstream model names in authenticated and published catalogs
    </label>
    <div class="form-actions">
      <button
        class="button button-primary"
        aria-busy={action.busy}
        disabled={action.busy ||
          !etag ||
          !access.allows('PUT /api/v1/routes/{route_id}/catalog')}
      >
        Save disclosure
      </button><button
        class="button button-secondary"
        type="button"
        disabled={action.busy || exposure.isFetching}
        onclick={reload}
      >
        Reload disclosure
      </button>
    </div>
  </form>
</section>

<style>
  form {
    display: grid;
    gap: var(--space);
  }
</style>
