<script lang="ts">
  import Callout from '#lib/components/Callout.svelte';
  import Skeleton from '#lib/components/Skeleton.svelte';
  import Overview from '#lib/features/overview/Overview.svelte';
  import ControlOverview from './ControlOverview.svelte';
  import { useServiceCapabilities } from '#lib/session/serviceCapabilities.svelte.js';
  import { errorMessage } from '#lib/management/http.js';
  const services = useServiceCapabilities();
</script>

{#if services.pending}
  <Skeleton label="Loading installation…" />
{:else if services.error}
  <Callout tone="danger">
    {errorMessage(services.error)}
    {#snippet actions()}<button
        class="button button-secondary button-sm"
        type="button"
        onclick={() => services.retry()}
      >
        Retry
      </button>{/snippet}
  </Callout>
{:else if services.gatewayAvailable}
  <Overview />
{:else}
  <ControlOverview />
{/if}
