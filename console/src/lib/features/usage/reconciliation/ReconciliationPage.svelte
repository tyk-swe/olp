<script lang="ts">
  import { goto } from '$app/navigation';
  import { resolve } from '$app/paths';
  import { page } from '$app/state';
  import Button from '#lib/components/Button.svelte';
  import DateTimeField from '#lib/components/DateTimeField.svelte';
  import Callout from '#lib/components/Callout.svelte';
  import ReconciliationPanel from './ReconciliationPanel.svelte';
  import {
    applyUsageDraft,
    defaultUsageState,
    readUsageState,
    usageDraft,
    usageProblem,
    usageSearch
  } from '#lib/features/usage/reports/usageState.js';

  const applied = $derived(readUsageState(page.url.searchParams, defaultUsageState()));
  const problem = $derived(usageProblem(applied));
  const shown = $derived(usageDraft(applied));

  function apply(event: SubmitEvent) {
    event.preventDefault();
    const form = new FormData(event.currentTarget as HTMLFormElement);
    const draft = { ...shown, start: String(form.get('start') ?? ''), end: String(form.get('end') ?? '') };
    void goto(resolve(`usage/reconciliation?${usageSearch(applyUsageDraft(draft, applied))}`));
  }
</script>

<form class="filter-bar" aria-label="Time range" onsubmit={apply}>
  <DateTimeField label="From" name="start" value={shown.start} required />
  <DateTimeField label="To" name="end" value={shown.end} required />
  <Button type="submit">Apply</Button>
</form>

{#if problem}
  <Callout tone="danger">{problem}</Callout>
{:else}
  <ReconciliationPanel start={applied.filters.start} end={applied.filters.end} />
{/if}
