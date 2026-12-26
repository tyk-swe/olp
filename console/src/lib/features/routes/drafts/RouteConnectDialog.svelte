<script lang="ts">
  import { createQuery } from '@tanstack/svelte-query';
  import Dialog from '#lib/components/Dialog.svelte';
  import { routeQueries, type ActiveRoute } from '#lib/domain/routes/api.js';
  import ConnectQuickstart from '#lib/features/access/api-keys/ConnectQuickstart.svelte';
  import { selectRouteConnectionExample } from '#lib/features/access/api-keys/connectionExample.js';

  let { route, onClose }: { route: ActiveRoute; onClose: () => void } = $props();

  const catalog = createQuery(() => routeQueries.catalog());
  const example = $derived(selectRouteConnectionExample(route, catalog.data));
</script>

<Dialog
  title={`Connect to ${route.slug}`}
  description="Use your saved API key ($OLP_API_KEY) to send requests through this route."
  size="wide"
  {onClose}
>
  {#if example}
    <ConnectQuickstart route={example.route} sdks={example.sdks} />
  {:else}
    <p class="muted">No supported SDK quickstart example is available for this route’s operations.</p>
  {/if}
</Dialog>

<style>
  p {
    margin: 0;
  }
</style>
