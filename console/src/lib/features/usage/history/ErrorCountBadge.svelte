<script lang="ts">
  import StatusBadge from '#lib/components/StatusBadge.svelte';
  import { errorBadgeLabel } from './historyListHelpers.js';

  let { errorCount }: { errorCount: number } = $props();
</script>

{#if errorCount > 0}
  <StatusBadge tone="danger" label={errorBadgeLabel(errorCount)} />
{:else}
  <StatusBadge tone="success" label="OK" />
{/if}
