<script lang="ts">
  import { page } from '$app/state';
  import RouteDraftEditor from '#lib/features/routes/drafts/RouteDraftEditor.svelte';
  const draft = $derived(page.url.searchParams.get('draft') === '1');
</script>

{#key `${page.params.routeId}:${draft}`}
  <RouteDraftEditor routeId={page.params.routeId} {draft} />
{/key}
