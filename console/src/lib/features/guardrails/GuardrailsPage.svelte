<script lang="ts">
  import { useAction } from '#lib/editing/action.svelte.js';
  import PageTitle from '#lib/shell/branding/PageTitle.svelte';
  import Callout from '#lib/components/Callout.svelte';
  import QueryView from '#lib/components/QueryView.svelte';
  import { combinedQuery } from './combinedQuery';
  import CredentialsPanel from './CredentialsPanel.svelte';
  import GuardrailAttachments from './GuardrailAttachments.svelte';
  import GuardrailDefinitionDialog from './GuardrailDefinitionDialog.svelte';
  import GuardrailDefinitionTable from './GuardrailDefinitionTable.svelte';
  import GuardrailEvaluation from './GuardrailEvaluation.svelte';
  import GuardrailPolicyDialog from './GuardrailPolicyDialog.svelte';
  import GuardrailPolicyTable from './GuardrailPolicyTable.svelte';
  import {
    useMutationIntent,
    usePrincipalLifetime
  } from '#lib/editing/mutationIntent.svelte.js';
  import { createQuery, useQueryClient } from '@tanstack/svelte-query';
  import { projectQueries } from '#lib/domain/projects/queries.js';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import { errorMessage } from '#lib/management/http.js';
  import {
    listCredentials,
    retireDefinition,
    retirePolicy,
    listPolicies,
    listAttachments,
    type Policy,
    type Entry,
    type Result,
    type Attachment
  } from './api';
  import { GUARDRAIL_PHASES } from '#lib/management/enums.js';
  import { type Definition } from '#lib/domain/guardrails/api.js';
  import { guardrailKeys } from '#lib/domain/guardrails/guardrailKeys.js';
  import { guardrailQueries } from '#lib/domain/guardrails/queries.js';

  const internalTypes: readonly Definition['type'][] = [
    'model',
    'semantic_guard',
    'decision_model',
    'typesafe',
    'plugin'
  ];
  type Tab = 'checks' | 'policies' | 'attachments' | 'credentials' | 'try';
  let { tab }: { tab: Tab } = $props();
  let definitionOpen = $state(false);
  let policyOpen = $state(false);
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
  const projects = createQuery(() => ({
    ...projectQueries.memberships(),
    enabled:
      tab === 'credentials' ||
      (tab === 'checks' && definitionOpen) ||
      (tab === 'policies' && policyOpen)
  }));
  const credentials = createQuery(() => ({
    queryKey: guardrailKeys.credentials(),
    queryFn: ({ signal }) => listCredentials(signal),
    enabled: tab === 'checks' && definitionOpen
  }));
  let credentialID = $state('');
  let creatingCredential = $state(false);
  const definitionIntent = useMutationIntent();
  const definitionActivationIntent = useMutationIntent();
  const policyIntent = useMutationIntent();
  const policyActivationIntent = useMutationIntent();
  const attachIntent = useMutationIntent();
  const capture = usePrincipalLifetime(() => {
    edit(null);
    editPolicy(null);
    configuration = '{}';
    clearEvaluation();
  });
  const loadingLabels: Record<Tab, string> = {
    checks: 'Loading checks…',
    policies: 'Loading policies…',
    attachments: 'Loading attachments…',
    credentials: 'Loading credentials…',
    try: 'Loading policies…'
  };
  const inventory = $derived(
    combinedQuery(
      {
        checks: [definitions],
        policies: [policies],
        attachments: [attachments],
        credentials: [],
        try: [policies]
      }[tab]
    )
  );
  const choices = $derived(
    tab === 'policies' ? definitions : tab === 'attachments' ? policies : null
  );
  const choiceName = $derived(tab === 'policies' ? 'checks' : 'policies');
  const action = useAction();
  let evaluating = $state(false);
  let evaluationRun = 0;
  const busy = $derived(action.busy || evaluating);
  let error = $state('');
  let definitionEditor = $state(0);
  let selected = $state<Definition | null>(null);
  let name = $state('');
  let project = $state('');
  let type = $state<Definition['type']>('builtin.keywords');
  let configuration = $state('{"words":["restricted"]}');
  let timeout = $state(1000);
  let onError = $state<NonNullable<Definition['on_error']>>('fail_closed');
  let egress = $state(false);
  let policyEditor = $state(0);
  let selectedPolicy = $state<Policy | null>(null);
  let policyName = $state('');
  let entries = $state<Entry[]>([]);
  let attachPolicy = $state('');
  let scope = $state<Attachment['scope']>('project');
  let scopeID = $state('');
  let order = $state(0);
  let evaluatePolicy = $state('');
  let phase = $state<Entry['phase']>('input');
  // Content stays in component memory and never enters a query cache or storage.
  let text = $state('');
  let result = $state<Result | null>(null);
  const external = $derived(
    !type.startsWith('builtin.') && !internalTypes.includes(type)
  );
  const canEdit = $derived(access.allows('POST /api/v1/guardrails'));
  async function refresh(current: () => boolean) {
    if (current())
      await client.invalidateQueries({ queryKey: guardrailKeys.root });
  }
  function captureEvaluation() {
    const current = capture();
    const run = ++evaluationRun;
    return () => current() && run === evaluationRun;
  }
  function clearEvaluation() {
    evaluationRun += 1;
    evaluating = false;
    text = '';
    result = null;
    error = '';
  }
  function openDefinition(value: Definition | null) {
    error = '';
    edit(value);
    definitionOpen = true;
  }
  function closeDefinition() {
    edit(null);
    definitionOpen = false;
  }
  function openPolicy(value: Policy | null) {
    error = '';
    editPolicy(value);
    policyOpen = true;
  }
  function closePolicy() {
    editPolicy(null);
    policyOpen = false;
  }
  function edit(value: Definition | null) {
    definitionEditor += 1;
    selected = value;
    name = value?.name ?? '';
    project = value?.project_id ?? project;
    type = value?.type ?? 'builtin.keywords';
    configuration = JSON.stringify(
      value?.configuration ?? { words: ['restricted'] },
      null,
      2
    );
    timeout = value?.timeout_ms ?? 1000;
    onError = value?.on_error ?? 'fail_closed';
    egress = value?.configuration?.content_egress === true;
    credentialID =
      typeof value?.configuration?.credential_ref === 'string'
        ? value.configuration.credential_ref
        : '';
    creatingCredential = false;
  }
  function editPolicy(value: Policy | null) {
    policyEditor += 1;
    selectedPolicy = value;
    policyName = value?.name ?? '';
    project = value?.project_id ?? project;
    entries = value?.entries.map((entry) => ({ ...entry })) ?? [];
  }
</script>

<PageTitle title="Guardrails" />
{#if error && !definitionOpen && !policyOpen}<Callout tone="danger">
    {error}
  </Callout>{/if}
{#if projects.isError}<Callout tone="danger" title="Projects didn’t load">
    {errorMessage(projects.error)}
    {#snippet actions()}<button
        class="button button-secondary button-sm"
        type="button"
        onclick={() => projects.refetch()}
      >
        Retry
      </button>{/snippet}
  </Callout>{/if}

{#if tab === 'checks'}
  <div class="toolbar">
    <p class="lede">
      A check inspects prompts or responses, for example for blocked words or
      personal data. Group checks into a policy to use them.
    </p>
    {#if canEdit}<div class="page-actions">
        <button
          class="button button-primary"
          onclick={() => openDefinition(null)}
        >
          New check
        </button>
      </div>{/if}
  </div>
{:else if tab === 'policies'}
  <div class="toolbar">
    <p class="lede">
      A policy runs its checks in order. Attach a policy to apply it to an
      installation, project, route or key.
    </p>
    {#if canEdit}<div class="page-actions">
        <button
          class="button button-primary"
          disabled={!definitions.data}
          onclick={() => openPolicy(null)}
        >
          New policy
        </button>
      </div>{/if}
  </div>
{/if}

{#if choices?.isError}
  <Callout
    tone="danger"
    title={choices.data
      ? `Couldn’t refresh ${choiceName}`
      : `Couldn’t load ${choiceName}`}
  >
    {errorMessage(choices.error)}
    {#snippet actions()}
      <button
        class="button button-secondary button-sm"
        type="button"
        onclick={() => choices?.refetch()}
      >
        Retry {choiceName}
      </button>
    {/snippet}
  </Callout>
{/if}

<QueryView
  query={inventory}
  loading={loadingLabels[tab]}
  errorTitle="Guardrails didn’t load"
  keepOnRefreshError
>
  {#if tab === 'checks'}
    <GuardrailDefinitionTable
      items={definitions.data ?? []}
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
      items={policies.data?.items ?? []}
      canEdit={!!definitions.data}
      canRetire={access.allows('DELETE /api/v1/guardrail-policies/{policy_id}')}
      onEdit={openPolicy}
      onRetire={retirePolicy}
      onRetired={async (value) => {
        if (selectedPolicy?.policy_id === value.policy_id) closePolicy();
        await policies.refetch();
      }}
    />
  {:else if tab === 'attachments'}
    <GuardrailAttachments
      items={attachments.data?.items ?? []}
      policies={policies.data?.items ?? []}
      {canEdit}
      {busy}
      bind:attachPolicy
      bind:scope
      bind:scopeID
      bind:order
      {action}
      {refresh}
      {attachIntent}
      bind:error
      onChanged={async () => {
        await client.invalidateQueries({ queryKey: guardrailKeys.root });
      }}
    />
  {:else if tab === 'credentials'}
    <CredentialsPanel projects={projects.data ?? []} />
  {:else}
    <GuardrailEvaluation
      policies={policies.data?.items ?? []}
      phases={GUARDRAIL_PHASES}
      {busy}
      canEvaluate={access.allows('POST /api/v1/guardrails/evaluate')}
      bind:evaluatePolicy
      bind:phase
      bind:text
      bind:result
      capture={captureEvaluation}
      clear={clearEvaluation}
      bind:evaluating
      bind:error
    />
  {/if}
</QueryView>

{#if tab === 'checks' && definitionOpen}
  <GuardrailDefinitionDialog
    {busy}
    {external}
    projects={projects.data ?? []}
    credentials={credentials.data ?? []}
    bind:name
    bind:project
    bind:type
    bind:configuration
    bind:credentialID
    bind:timeout
    bind:egress
    bind:onError
    bind:creatingCredential
    {action}
    {refresh}
    {definitionIntent}
    {definitionActivationIntent}
    {definitionEditor}
    bind:error
    bind:selected
    onClose={closeDefinition}
  />
{:else if tab === 'policies' && policyOpen}
  <GuardrailPolicyDialog
    {busy}
    phases={GUARDRAIL_PHASES}
    definitions={definitions.data ?? []}
    projects={projects.data ?? []}
    bind:policyName
    bind:project
    bind:entries
    {action}
    {refresh}
    {policyIntent}
    {policyActivationIntent}
    {policyEditor}
    bind:error
    bind:selectedPolicy
    onClose={closePolicy}
  />
{/if}
