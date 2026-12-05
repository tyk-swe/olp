<script lang="ts">
  import { page } from '$app/state';
  import ApiKeyEditorPage from '#lib/features/access/api-keys/ApiKeyEditorPage.svelte';
  import RoutingPolicyEditor from '#lib/features/routes/RoutingPolicyEditor.svelte';
</script>

{#key page.params.keyId}
  <ApiKeyEditorPage keyId={page.params.keyId} {RoutingPolicyEditor} />
{/key}
