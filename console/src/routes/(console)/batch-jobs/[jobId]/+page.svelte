<script lang="ts">
  import { page } from '$app/state';
  import BatchJobsPage from '#lib/features/batches/BatchJobsPage.svelte';
  import { batchJobList } from '#lib/features/batches/batchJobListState.js';

  let listState = batchJobList.get();
</script>

{#key page.params.jobId}
  <BatchJobsPage jobId={page.params.jobId} bind:listState />
{/key}
