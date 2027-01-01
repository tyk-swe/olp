<script lang="ts">
  import { page } from '$app/state';
  import TraceWaterfallPage from '#lib/features/usage/traces/TraceWaterfallPage.svelte';

  const traceId = $derived(page.params.traceId ?? '');
  const projectId = $derived(page.url.searchParams.get('project_id') ?? undefined);
  const returnQuery = $derived(page.url.searchParams.get('return') ?? undefined);
</script>

{#key `${traceId}:${projectId ?? ''}`}
  <TraceWaterfallPage {traceId} {projectId} {returnQuery} />
{/key}
