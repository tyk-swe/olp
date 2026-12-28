<script lang="ts">
  import { page } from '$app/state';
  import RouteRevisionHistory from '#lib/features/routes/revisions/RouteRevisionHistory.svelte';
</script>

{#key page.params.routeId}
  <RouteRevisionHistory routeId={page.params.routeId ?? ''} />
{/key}
