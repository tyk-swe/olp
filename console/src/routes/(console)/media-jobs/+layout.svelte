<script lang="ts">
  import { page } from '$app/state';
  import { mediaJobList } from '#lib/features/media/mediaJobListState.js';

  let { children } = $props();
  mediaJobList.init(() => (page.params.jobId ? `/${page.params.jobId}` : ''));
</script>

{@render children()}
