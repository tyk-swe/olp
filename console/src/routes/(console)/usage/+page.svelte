<script lang="ts">
  import { page } from '$app/state';
  import Button from '#lib/components/Button.svelte';
  import PageTitle from '#lib/shell/branding/PageTitle.svelte';
  import UsagePage from '#lib/features/usage/reports/UsagePage.svelte';
  import UsageSpendComparison from '#lib/features/usage/reports/UsageSpendComparison.svelte';
  import { defaultUsageState, readUsageState } from '#lib/features/usage/reports/usageState.js';

  let comparing = $state(false);
</script>

<PageTitle title="Usage" />

{#if comparing}
  <Button onclick={() => (comparing = false)}>Back to summary</Button>
  <UsageSpendComparison filters={readUsageState(page.url.searchParams, defaultUsageState()).filters} />
{:else}
  <UsagePage>
    <Button onclick={() => (comparing = true)}>Compare with previous period</Button>
  </UsagePage>
{/if}
