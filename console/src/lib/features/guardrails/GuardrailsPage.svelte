<script lang="ts">
  import Button from '#lib/components/Button.svelte';
  import QueryError from '#lib/components/QueryError.svelte';
  import QueryView from '#lib/components/QueryView.svelte';
  import PageTitle from '#lib/shell/branding/PageTitle.svelte';
  import { createQuery, useQueryClient } from '@tanstack/svelte-query';
  import { guardrailKeys } from '#lib/domain/guardrails/guardrailKeys.js';
  import { guardrailQueries } from '#lib/domain/guardrails/queries.js';
  import type { Definition } from '#lib/domain/guardrails/api.js';
  import { projectQueries } from '#lib/domain/projects/queries.js';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import CredentialsPanel from './CredentialsPanel.svelte';
  import GuardrailAttachments from './GuardrailAttachments.svelte';
  import GuardrailDefinitionDialog from './GuardrailDefinitionDialog.svelte';
  import GuardrailDefinitionTable from './GuardrailDefinitionTable.svelte';
  import GuardrailEvaluation from './GuardrailEvaluation.svelte';
  import GuardrailPolicyDialog from './GuardrailPolicyDialog.svelte';
  import GuardrailPolicyTable from './GuardrailPolicyTable.svelte';
  import { listAttachments, listCredentials, listPolicies, retireDefinition, retirePolicy, type Policy } from './api';
  import { combinedQuery } from './combinedQuery';
  import { definitionDraft, type DefinitionDraft } from './definitionDraft';
  import { policyDraft, type PolicyDraft } from './policyDraft';

  type Tab = 'checks' | 'policies' | 'attachments' | 'credentials' | 'try';
  let { tab }: { tab: Tab } = $props();
  const access = useRole();
  const client = useQueryClient();
  const definitions = createQuery(() => ({
    ...guardrailQueries.definitions(),
    enabled: tab === 'checks' || tab === 'policies'
  }));
  const policies = createQuery(() => ({
    queryKey: guardrailKeys.policies(),
    queryFn: ({ signal }) => listPolicies(signal),
    enabled: tab === 'policies' || tab === 'attachments' || tab === 'try'
  }));
  const attachments = createQuery(() => ({
    queryKey: guardrailKeys.attachments(),
    queryFn: ({ signal }) => listAttachments(signal),
    enabled: tab === 'attachments'
  }));
  let definitionOpen = $state(false);
  let policyOpen = $state(false);
  const projects = createQuery(() => ({
    ...projectQueries.memberships(),
    enabled: tab === 'credentials' || (tab === 'checks' && definitionOpen) || (tab === 'policies' && policyOpen)
  }));
  const credentials = createQuery(() => ({
    queryKey: guardrailKeys.credentials(),
    queryFn: ({ signal }) => listCredentials(signal),
    enabled: tab === 'checks' && definitionOpen
  }));
  const loadingLabels: Record<Tab, string> = {
    checks: 'Loading checks…',
    policies: 'Loading policies…',
    attachments: 'Loading attachments…',
    credentials: 'Loading credentials…',
    try: 'Loading policies…'
  };
  const inventory = $derived(
    combinedQuery(
      { checks: [definitions], policies: [policies], attachments: [attachments], credentials: [], try: [policies] }[tab]
    )
  );
  const choices = $derived(tab === 'policies' ? definitions : tab === 'attachments' ? policies : null);
  const choiceName = $derived(tab === 'policies' ? 'checks' : 'policies');
  const canEdit = $derived(access.allows('POST /api/v1/guardrails'));
  let lastProject = $state('');
  let definitionEditor = $state(0);
  let selected = $state<Definition | null>(null);
  let definitionForm = $state<DefinitionDraft>(definitionDraft(null));
  let policyEditor = $state(0);
  let selectedPolicy = $state<Policy | null>(null);
  let policyForm = $state<PolicyDraft>(policyDraft(null));

  async function refresh(current: () => boolean) {
    if (current()) await client.invalidateQueries({ queryKey: guardrailKeys.root });
  }

  $effect(() => {
    if (definitionOpen) lastProject = definitionForm.project;
    if (policyOpen) lastProject = policyForm.project;
  });

  function openDefinition(value: Definition | null) {
    editDefinition(value);
    definitionOpen = true;
  }

  function closeDefinition() {
    editDefinition(null);
    definitionOpen = false;
  }

  function editDefinition(value: Definition | null) {
    definitionEditor += 1;
    selected = value;
    definitionForm = definitionDraft(value, lastProject);
  }

  function openPolicy(value: Policy | null) {
    editPolicy(value);
    policyOpen = true;
  }

  function closePolicy() {
    editPolicy(null);
    policyOpen = false;
  }

  function editPolicy(value: Policy | null) {
    policyEditor += 1;
    selectedPolicy = value;
    policyForm = policyDraft(value, lastProject);
  }
</script>

<PageTitle title="Guardrails" />
<QueryError query={projects} title="Projects didn’t load" />

{#if tab === 'checks'}
  <div class="toolbar">
    <p class="lede">
      A check inspects prompts or responses, for example for blocked words or personal data. Group checks into a policy
      to use them.
    </p>
    {#if canEdit}<div class="page-actions">
        <Button variant="primary" onclick={() => openDefinition(null)}>New check</Button>
      </div>{/if}
  </div>
{:else if tab === 'policies'}
  <div class="toolbar">
    <p class="lede">
      A policy runs its checks in order. Attach a policy to apply it to an installation, project, route or key.
    </p>
    {#if canEdit}<div class="page-actions">
        <Button variant="primary" disabled={!definitions.data} onclick={() => openPolicy(null)}>New policy</Button>
      </div>{/if}
  </div>
{/if}

{#if choices}<QueryError
    query={choices}
    title={choices.data ? `Couldn’t refresh ${choiceName}` : `Couldn’t load ${choiceName}`}
    retryLabel={`Retry ${choiceName}`}
  />{/if}

{#if tab === 'checks'}
  <GuardrailDefinitionTable
    query={definitions}
    canRetire={access.allows('DELETE /api/v1/guardrails/{guardrail_id}')}
    onEdit={openDefinition}
    onRetire={retireDefinition}
    onRetired={async (value) => {
      if (selected?.id === value.id) closeDefinition();
      await definitions.refetch();
    }}
  />
{:else if tab === 'policies'}
  <GuardrailPolicyTable
    query={policies}
    canEdit={!!definitions.data}
    canRetire={access.allows('DELETE /api/v1/guardrail-policies/{policy_id}')}
    onEdit={openPolicy}
    onRetire={retirePolicy}
    onRetired={async (value) => {
      if (selectedPolicy?.policy_id === value.policy_id) closePolicy();
      await policies.refetch();
    }}
  />
{:else}
  <QueryView query={inventory} loading={loadingLabels[tab]} errorTitle="Guardrails didn’t load" keepOnRefreshError>
    {#if tab === 'attachments'}
      <GuardrailAttachments
        items={attachments.data?.items ?? []}
        policies={policies.data?.items ?? []}
        {canEdit}
        {refresh}
        onChanged={async () => {
          await client.invalidateQueries({ queryKey: guardrailKeys.root });
        }}
      />
    {:else if tab === 'credentials'}
      <CredentialsPanel projects={projects.data ?? []} />
    {:else}
      <GuardrailEvaluation
        policies={policies.data?.items ?? []}
        canEvaluate={access.allows('POST /api/v1/guardrails/evaluate')}
      />
    {/if}
  </QueryView>
{/if}

{#if tab === 'checks' && definitionOpen}
  <GuardrailDefinitionDialog
    projects={projects.data ?? []}
    credentials={credentials.data ?? []}
    bind:draft={definitionForm}
    {refresh}
    {definitionEditor}
    bind:selected
    onClose={closeDefinition}
  />
{:else if tab === 'policies' && policyOpen}
  <GuardrailPolicyDialog
    definitions={definitions.data ?? []}
    projects={projects.data ?? []}
    bind:draft={policyForm}
    {refresh}
    {policyEditor}
    bind:selectedPolicy
    onClose={closePolicy}
  />
{/if}
