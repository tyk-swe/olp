<script lang="ts">
  import Button from '#lib/components/Button.svelte';
  import CheckField from '#lib/components/CheckField.svelte';
  import FormActions from '#lib/components/FormActions.svelte';
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import Callout from '#lib/components/Callout.svelte';
  import { notify } from '#lib/components/toasts.svelte.js';
  import { createQuery, useQueryClient } from '@tanstack/svelte-query';
  import { useAction } from '#lib/editing/action.svelte.js';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import type { components } from '#lib/management/schema.js';
  import { apiClient } from '#lib/session/client.js';
  import { errorMessage, ifMatch, unwrap } from '#lib/management/http.js';
  import { catalogKeys } from '#lib/domain/routes/api.js';

  type Exposure = components['schemas']['RouteCatalogExposureResponse'];

  async function getExposure(id: string, signal?: AbortSignal): Promise<Exposure> {
    return unwrap(
      await apiClient.GET('/api/v1/routes/{route_id}/catalog', { params: { path: { route_id: id } }, signal })
    );
  }

  async function putExposure(id: string, value: Exposure): Promise<Exposure> {
    return unwrap(
      await apiClient.PUT('/api/v1/routes/{route_id}/catalog', {
        params: { path: { route_id: id }, header: ifMatch(value.etag) },
        body: { expose_upstream_models: value.expose_upstream_models }
      })
    );
  }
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
  {#if exposure.isError}<Callout tone="danger">
      {errorMessage(exposure.error)}
    </Callout>{/if}
  <FormErrorSummary message={action.error} />

  <form class="stack" onsubmit={save}>
    <CheckField
      label="Disclose upstream model names in authenticated and published catalogs"
      bind:checked={exposed}
      disabled={action.busy || !etag || !access.allows('PUT /api/v1/routes/{route_id}/catalog')}
    />
    <FormActions
      submit="Save disclosure"
      busy={action.busy}
      disabled={!etag || !access.allows('PUT /api/v1/routes/{route_id}/catalog')}
    >
      <Button disabled={action.busy || exposure.isFetching} onclick={reload}>Reload disclosure</Button>
    </FormActions>
  </form>
</section>
