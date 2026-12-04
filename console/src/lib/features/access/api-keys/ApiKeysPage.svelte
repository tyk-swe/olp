<script lang="ts">
  import PageTitle from '#lib/shell/branding/PageTitle.svelte';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import type { ApiKeySecret } from '#lib/features/access/api-keys/api.js';
  import type { ApiKey } from '#lib/domain/api-keys/api.js';
  import ApiKeyInventory from '#lib/features/access/api-keys/ApiKeyInventory.svelte';
  import ApiKeySecretDialog from '#lib/features/access/api-keys/ApiKeySecretDialog.svelte';
  import type { ApiKeyListState } from '#lib/features/access/api-keys/apiKeyListState.js';
  import { usePrincipalLifetime } from '#lib/editing/mutationIntent.svelte.js';

  let { listState = $bindable() }: { listState: ApiKeyListState } = $props();

  const access = useRole();
  let rotated = $state.raw<{ secret: ApiKeySecret; policy: ApiKey } | null>(
    null
  );

  usePrincipalLifetime(() => {
    rotated = null;
  });
</script>

<PageTitle title="API keys" />

{#if rotated}
  <ApiKeySecretDialog
    {...rotated}
    context="rotated"
    onClose={() => (rotated = null)}
  />
{/if}

<ApiKeyInventory
  bind:listState
  canManage={access.allows('POST /api/v1/api-keys')}
  onSecret={(secret, policy) => (rotated = { secret, policy })}
/>
