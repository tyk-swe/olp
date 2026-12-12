<script lang="ts">
  import { page } from '$app/state';
  import RouteRevisionHistory from '#lib/features/routes/revisions/RouteRevisionHistory.svelte';
</script>

<RouteRevisionHistory routeId={page.params.routeId ?? ''} />
