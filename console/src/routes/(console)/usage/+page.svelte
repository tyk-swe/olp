<script lang="ts">
  import { page } from '$app/state';
  import Button from '#lib/components/Button.svelte';
  import PageTitle from '#lib/shell/branding/PageTitle.svelte';
  import UsagePage from '#lib/features/usage/UsagePage.svelte';
  import UsageSpendComparison from '#lib/features/usage/UsageSpendComparison.svelte';
  import { defaultUsageState, readUsageState } from '#lib/features/usage/usageState.js';

  let comparing = $state(false);
</script>

<PageTitle title="Usage" />
<Button aria-pressed={comparing} onclick={() => (comparing = !comparing)}>Compare with previous period</Button>

{#if comparing}
  <UsageSpendComparison filters={readUsageState(page.url.searchParams, defaultUsageState()).filters} />
{:else}
  <UsagePage />
{/if}
