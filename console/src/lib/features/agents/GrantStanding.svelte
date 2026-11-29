<script lang="ts">
  import EmptyState from '#lib/components/EmptyState.svelte';
  import QueryView from '#lib/components/QueryView.svelte';
  import ScrollTable from '#lib/components/ScrollTable.svelte';
  import { formatDate, stateTitle } from '#lib/format.js';
  import type { components } from '#lib/management/schema.js';
  import type { CreateQueryResult } from '@tanstack/svelte-query';

  type Grant = components['schemas']['MCPUserGrantStanding'];

  const identityKinds: Record<Grant['binding']['identity']['kind'], string> = {
    api_key: 'API key',
    end_user: 'End user'
  };
  const tones: Record<Grant['state'], string> = {
    active: 'success',
    pending: 'warning',
    denied: 'danger',
    failed: 'danger',
    expired: '',
    revoked: ''
  };

  let {
    grants,
    working,
    onRevoke
  }: {
    grants: CreateQueryResult<Grant[]>;
    working: boolean;
    onRevoke: (grantID: string) => void;
  } = $props();
</script>

<section class="section">
  <h2>Grant standing</h2>
  <QueryView
    query={grants}
    loading="Loading grants"
    updating={grants.isFetching}
    emptyWhen={!grants.data?.length}
  >
    {#snippet empty()}
      <EmptyState title="No personal grants or enrollments" />
    {/snippet}
    <ScrollTable label="Personal grants" busy={grants.isFetching}>
      <table class="data-table">
        <thead>
          <tr>
            <th scope="col">Resource</th><th scope="col">Individual</th><th
              scope="col"
            >
              Audience and scopes
            </th><th scope="col">Standing</th><th scope="col">Expires</th><th
              scope="col"
            >
              Action
            </th>
          </tr>
        </thead>
        <tbody>
          {#each grants.data ?? [] as grant (grant.id)}
            <tr>
              <td>
                <code>{grant.binding.agent_id ?? grant.binding.server_id}</code>
              </td>
              <td>
                {identityKinds[grant.binding.identity.kind]}<br /><code>
                  {grant.binding.identity.id}
                </code>
              </td>
              <td>
                {grant.binding.oauth?.audience}<br
                />{grant.binding.oauth?.scopes.join(' ')}
              </td>
              <td>
                <span class="badge {tones[grant.state]}">
                  {stateTitle(grant.state)}
                </span>
              </td>
              <td>{formatDate(grant.expires_at)}</td>
              <td>
                {#if grant.grant_id && grant.state !== 'revoked'}<button
                    class="button button-secondary button-sm"
                    disabled={working || grants.isFetching}
                    onclick={() => onRevoke(grant.grant_id!)}
                  >
                    Revoke
                  </button>{/if}
              </td>
            </tr>
          {/each}
        </tbody>
      </table>
    </ScrollTable>
  </QueryView>
</section>
