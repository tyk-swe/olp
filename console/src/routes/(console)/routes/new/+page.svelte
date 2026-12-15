<script lang="ts">
  import { page } from '$app/state';
  import RouteDraftEditor from '#lib/features/routes/drafts/RouteDraftEditor.svelte';
  const modelId = $derived(page.url.searchParams.get('model') ?? '');
</script>

{#key modelId}
  <RouteDraftEditor {modelId} />
{/key}
