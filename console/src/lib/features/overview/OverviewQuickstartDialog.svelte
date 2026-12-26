<script lang="ts">
  import { createQuery } from '@tanstack/svelte-query';
  import Dialog from '#lib/components/Dialog.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import Skeleton from '#lib/components/Skeleton.svelte';
  import { routeQueries, selectActiveRoutes } from '#lib/domain/routes/api.js';
  import ConnectQuickstart from '#lib/features/access/api-keys/ConnectQuickstart.svelte';
  import { selectRouteConnectionExample } from '#lib/features/access/api-keys/connectionExample.js';
  import type { SdkExample } from '#lib/features/access/api-keys/sdkSnippets.js';
  import { useRole } from '#lib/session/useRole.svelte.js';

  let { onClose }: { onClose: () => void } = $props();

  const fallbackSdks: readonly SdkExample[] = [{ sdk: 'openai', method: 'chat.completions' }];
  const access = useRole();
  const canReadRoutes = $derived(access.allows('GET /api/v1/routes'));
  const routes = createQuery(() => ({ ...routeQueries.all(), enabled: canReadRoutes }));
  const catalog = createQuery(() => ({ ...routeQueries.catalog(), enabled: canReadRoutes }));
  const activeRoutes = $derived(selectActiveRoutes(routes.data ?? []));
  const routeExamples = $derived(
    activeRoutes.map((route) => selectRouteConnectionExample(route, catalog.data)).filter((item) => item !== undefined)
  );
  let chosenRoute = $state('');
  const selectedExample = $derived(routeExamples.find((item) => item.route === chosenRoute) ?? routeExamples[0]);
  const routeOptions = $derived(routeExamples.map((item) => ({ value: item.route, label: item.route })));
  const loading = $derived(canReadRoutes && (routes.isPending || catalog.isPending));
</script>

<Dialog
  title="Quickstart"
  description="Copy a ready-to-run client snippet using your gateway base URL and API key ($OLP_API_KEY)."
  size="wide"
  {onClose}
>
  <div class="quickstart-dialog">
    {#if loading}
      <Skeleton label="Loading active routes…" rows={4} />
    {:else if selectedExample}
      {#if routeOptions.length > 1}
        <SelectField
          label="Route"
          value={selectedExample.route}
          options={routeOptions}
          onchange={(event) => (chosenRoute = event.currentTarget.value)}
        />
      {/if}
      <ConnectQuickstart route={selectedExample.route} sdks={selectedExample.sdks} />
    {:else}
      <p class="section-help">
        Create and activate a route, then replace <code>your-route-slug</code> with your route slug.
      </p>
      <ConnectQuickstart route="your-route-slug" sdks={fallbackSdks} />
    {/if}
  </div>
</Dialog>

<style>
  .quickstart-dialog {
    display: grid;
    grid-template-columns: minmax(0, 1fr);
    gap: var(--space);
  }

  p {
    margin: 0;
  }
</style>
