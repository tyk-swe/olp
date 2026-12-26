<script lang="ts">
  import PageTitle from '#lib/shell/branding/PageTitle.svelte';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import type { ApiKeySecret } from '#lib/features/access/api-keys/api.js';
  import type { ConnectionPolicy } from '#lib/features/access/api-keys/connectionExample.js';
  import ApiKeyInventory from '#lib/features/access/api-keys/ApiKeyInventory.svelte';
  import ApiKeySecretDialog from '#lib/features/access/api-keys/ApiKeySecretDialog.svelte';
  import type { ApiKeyListState } from '#lib/features/access/api-keys/apiKeyListState.js';

  let { listState = $bindable() }: { listState: ApiKeyListState } = $props();

  const access = useRole();
  let revealed = $state.raw<{ secret: ApiKeySecret; policy: ConnectionPolicy; context: 'created' | 'rotated' } | null>(
    null
  );
</script>

<PageTitle title="API keys" />

{#if revealed}
  <ApiKeySecretDialog
    secret={revealed.secret}
    policy={revealed.policy}
    context={revealed.context}
    onClose={() => (revealed = null)}
  />
{/if}

<ApiKeyInventory
  bind:listState
  canManage={access.allows('POST /api/v1/api-keys')}
  canSelfServe={access.allows('POST /api/v1/personal-api-keys')}
  currentUserId={access.user?.id ?? ''}
  onSecret={(secret, policy, context = 'rotated') => (revealed = { secret, policy, context })}
/>
