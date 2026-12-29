<script lang="ts">
  import { page } from '$app/state';
  import MCPServerDetailPage from '#lib/features/agents/servers/MCPServerDetailPage.svelte';
</script>

{#key page.params.serverId}
  <MCPServerDetailPage serverId={page.params.serverId ?? ''} />
{/key}
