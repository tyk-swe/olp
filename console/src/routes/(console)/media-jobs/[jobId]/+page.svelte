<script lang="ts">
  import { page } from '$app/state';
  import MediaJobsPage from '#lib/features/media/MediaJobsPage.svelte';
  import { mediaJobList } from '#lib/features/media/mediaJobListState.js';

  let listState = mediaJobList.get();
</script>

{#key page.params.jobId}
  <MediaJobsPage jobId={page.params.jobId} bind:listState />
{/key}
