<script lang="ts">
  import Button from '#lib/components/Button.svelte';
  import Callout from '#lib/components/Callout.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import QueryTable from '#lib/components/QueryTable.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import { emptyCursorHistory, resetCursor } from '#lib/listing/pagination.js';
  import PageTitle from '#lib/shell/branding/PageTitle.svelte';
  import { formatDate } from '#lib/format.js';
  import { createQuery } from '@tanstack/svelte-query';
  import { page } from '$app/state';
  import { errorMessage } from '#lib/management/http.js';
  import { projectQueries } from '#lib/domain/projects/queries.js';
  import { agentQueries } from '#lib/features/agents/queries.js';
  import ListPager from '#lib/features/agents/ListPager.svelte';

  const initialProject = page.url?.searchParams.get('project_id') ?? '';
  const initialDelegationID = page.url?.searchParams.get('delegation_id') ?? '';
  let project = $state(initialProject);
  let delegationID = $state(initialDelegationID);
  let applied = $state.raw({ project: initialProject, delegationID: initialDelegationID });
  const pagination = $state(emptyCursorHistory());
  const projects = createQuery(projectQueries.memberships);
  const delegations = createQuery(() =>
    agentQueries.delegations(applied.project, pagination.cursor, applied.delegationID)
  );
</script>

<PageTitle title="Delegations" />
<form
  class="filter-bar"
  onsubmit={(event) => {
    event.preventDefault();
    applied = { project, delegationID: delegationID.trim() };
    resetCursor(pagination);
  }}
>
  <SelectField
    label="Project"
    name="project"
    placeholder="All authorized projects"
    options={(projects.data ?? []).map((value) => ({ value: value.id, label: value.name }))}
    bind:value={project}
  />
  <InputField label="Delegation ID" bind:value={delegationID} />
  <Button type="submit">Filter</Button>
</form>
{#if projects.error}<Callout tone="danger">{errorMessage(projects.error)}</Callout>{/if}
<QueryTable
  query={delegations}
  rows={delegations.data?.items}
  key={(delegation) => delegation.id}
  label="Delegations"
  loading="Loading delegations…"
  emptyTitle="No delegations in this view"
  columns={[
    'Delegation',
    'Project',
    'Delegating principal',
    'Agent principal',
    'State',
    'Pair spend / limit',
    'Expires'
  ]}
>
  {#snippet row(delegation)}
    <td><code>{delegation.id}</code></td>
    <td>{projects.data?.find((project) => project.id === delegation.project_id)?.name ?? delegation.project_id}</td>
    <td>
      {#if delegation.member_id}Member <code>{delegation.member_id}</code><br />{/if}API key
      <code>{delegation.api_key_id}</code>
    </td>
    <td><code>{delegation.agent_id}</code></td>
    <td>
      {#if delegation.revoked_at}Revoked{:else if delegation.member_authorized === false}Member authority inactive{:else if delegation.api_key_revoked_at}API
        key revoked{:else if delegation.agent_revoked_at}Agent revoked{:else if delegation.consent_pending}Consent
        pending{:else if new Date(delegation.expires_at).getTime() <= Date.now()}Expired{:else if delegation.consumed_at}Consumed{:else}Issued{/if}
    </td>
    <td>
      <div>Daily: {delegation.budget.daily.accrued} / {delegation.budget_policy?.daily_cost_limit ?? 'Unlimited'}</div>
      <div>
        Weekly: {delegation.budget.weekly?.accrued ?? 'Unavailable'} / {delegation.budget_policy?.weekly_cost_limit ??
          'Unlimited'}
      </div>
      <div>
        Monthly: {delegation.budget.monthly.accrued} / {delegation.budget_policy?.monthly_cost_limit ?? 'Unlimited'}
      </div>
      <div>Basis: {delegation.budget.cost_basis ?? 'cost'}</div>
      {#if delegation.budget.unpriced_attempts || delegation.budget.uncharged_attempts}<div>
          Some usage has no price or charge
        </div>{/if}
    </td>
    <td>{formatDate(delegation.expires_at)}</td>
  {/snippet}
</QueryTable>
<ListPager {pagination} query={delegations} label="Delegation pages" />
