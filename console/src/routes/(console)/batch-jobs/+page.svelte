<script lang="ts">
  import BatchJobsPage from '#lib/features/batches/BatchJobsPage.svelte';
  import { batchJobList } from '#lib/features/batches/batchJobListState.js';

  let listState = batchJobList.get();
</script>

<BatchJobsPage bind:listState />
