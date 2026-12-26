<script lang="ts">
  import { page } from '$app/state';
  import { batchJobList } from '#lib/features/batches/batchJobListState.js';

  let { children } = $props();
  batchJobList.init(() => (page.params.jobId ? `/${page.params.jobId}` : ''));
</script>

{@render children()}
