<script lang="ts">
  import QueryView from '#lib/components/QueryView.svelte';
  import { errorMessage } from '#lib/management/http.js';
  import type { PlaygroundState } from './playgroundState.svelte';

  let { routes }: { routes: PlaygroundState['routes'] } = $props();
</script>

<QueryView
  query={routes}
  loading="Loading active routes…"
  failure={`${errorMessage(routes.error, 'Active routes could not be loaded.')} You can still enter a route slug.`}
  retryLabel="Retry routes"
  compact
>
  {#if routes.data?.length === 0}
    <small>No active routes are available. Activate a route to get started.</small>
  {/if}
</QueryView>
