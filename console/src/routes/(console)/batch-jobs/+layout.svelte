<script lang="ts">
  import { page } from '$app/state';
  import { syncListWithUrl } from '#lib/listing/urlSync.svelte.js';
  import { batchJobList, batchJobUrl } from '#lib/features/batches/batchJobListState.js';

  let { children } = $props();
  const listState = $state(batchJobUrl.state(page.url.searchParams));
  syncListWithUrl(listState, batchJobUrl, { detail: () => (page.params.jobId ? `/${page.params.jobId}` : '') });
  batchJobList.set(listState);
</script>

{@render children()}
