<script lang="ts">
  import Button from '#lib/components/Button.svelte';
  import QueryTable from '#lib/components/QueryTable.svelte';
  import StatusBadge from '#lib/components/StatusBadge.svelte';
  import { formatDate, stateTitle } from '#lib/format.js';
  import type { components } from '#lib/management/schema.js';
  import type { CreateQueryResult } from '@tanstack/svelte-query';

  type Grant = components['schemas']['MCPUserGrantStanding'];

  const identityKinds: Record<Grant['binding']['identity']['kind'], string> = {
    api_key: 'API key',
    end_user: 'End user'
  };
  const tones: Record<Grant['state'], 'success' | 'warning' | 'danger' | 'neutral'> = {
    active: 'success',
    pending: 'warning',
    denied: 'danger',
    failed: 'danger',
    expired: 'neutral',
    revoked: 'neutral'
  };

  let {
    grants,
    working,
    revokingId = '',
    onRevoke
  }: {
    grants: CreateQueryResult<Grant[]>;
    working: boolean;
    revokingId?: string;
    onRevoke: (grantID: string) => void;
  } = $props();
</script>

<section class="section">
  <h2>Grant standing</h2>
  <QueryTable
    query={grants}
    rows={grants.data}
    key={(grant) => grant.id}
    label="Personal grants"
    loading="Loading grants"
    emptyTitle="No personal grants or enrollments"
    emptyText="Active personal tool grants and pending enrollments will appear here once authorized."
    columns={['Resource', 'Individual', 'Audience and scopes', 'Standing', 'Expires', 'Action']}
  >
    {#snippet row(grant)}
      <td><code>{grant.binding.agent_id ?? grant.binding.server_id}</code></td>
      <td>{identityKinds[grant.binding.identity.kind]}<br /><code>{grant.binding.identity.id}</code></td>
      <td>{grant.binding.oauth?.audience}<br />{grant.binding.oauth?.scopes.join(' ')}</td>
      <td><StatusBadge label={stateTitle(grant.state)} tone={tones[grant.state]} /></td>
      <td>{formatDate(grant.expires_at)}</td>
      <td>
        {#if grant.grant_id && grant.state !== 'revoked'}
          <Button
            small
            disabled={working || grants.isFetching}
            busy={revokingId === grant.grant_id}
            srContext={`grant for ${grant.binding.agent_id ?? grant.binding.server_id}`}
            onclick={() => onRevoke(grant.grant_id!)}
          >
            Revoke
          </Button>
        {/if}
      </td>
    {/snippet}
  </QueryTable>
</section>
