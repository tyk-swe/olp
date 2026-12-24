<script lang="ts">
  import { page } from '$app/state';
  import RouteDraftEditor from '#lib/features/routes/drafts/RouteDraftEditor.svelte';
  const modelId = $derived(page.url.searchParams.get('model') ?? '');
  const cloneId = $derived(page.url.searchParams.get('clone') ?? '');
</script>

{#key `${modelId}:${cloneId}`}
  <RouteDraftEditor {modelId} {cloneId} />
{/key}
