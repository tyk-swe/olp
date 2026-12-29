<script lang="ts">
  import { untrack } from 'svelte';
  import Advanced from '#lib/components/Advanced.svelte';
  import Button from '#lib/components/Button.svelte';
  import QueryError from '#lib/components/QueryError.svelte';
  import QueryView from '#lib/components/QueryView.svelte';
  import { createQuery, useQueryClient } from '@tanstack/svelte-query';
  import { guardrailKeys, guardrailQueries, type Definition } from '#lib/domain/guardrails/api.js';
  import { projectQueries } from '#lib/domain/projects/api.js';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import CredentialsPanel from './CredentialsPanel.svelte';
  import GuardrailAnalytics from './GuardrailAnalytics.svelte';
  import GuardrailAttachments from './GuardrailAttachments.svelte';
  import GuardrailDefinitionDialog from './GuardrailDefinitionDialog.svelte';
  import GuardrailDefinitionTable from './GuardrailDefinitionTable.svelte';
  import GuardrailPolicyDialog from './GuardrailPolicyDialog.svelte';
  import GuardrailPolicyTable from './GuardrailPolicyTable.svelte';
  import GuardrailPolicyTemplatesDialog from './GuardrailPolicyTemplatesDialog.svelte';
  import GuardrailTestDrawer, { type TestDrawerMode } from './GuardrailTestDrawer.svelte';
  import { listAttachments, listCredentials, listPolicies, retireDefinition, retirePolicy, type Policy } from './api';
  import { combinedQuery } from './combinedQuery';
  import { definitionDraft, type DefinitionDraft } from './definitionDraft';
  import { policyDraft, type PolicyDraft } from './policyDraft';

  type Tab = 'checks' | 'policies' | 'attachments' | 'analytics';
  let {
    tab,
    initialTestMode = null,
    initialCredentialsOpen = false,
    onCloseTestDrawer
  }: {
    tab: Tab;
    initialTestMode?: TestDrawerMode | null;
    initialCredentialsOpen?: boolean;
    onCloseTestDrawer?: () => void;
  } = $props();

  const access = useRole();
  const client = useQueryClient();

  let definitionOpen = $state(false);
  let policyOpen = $state(false);
  let templatesOpen = $state(false);
  let credentialsOpened = $state(untrack(() => initialCredentialsOpen));
  let testDrawerOpen = $state(false);
  let testDrawerMode = $state<TestDrawerMode>('preview');
  let testRouteId = $state('');
  let testKeyId = $state('');
  let testPolicyRevisionId = $state('');
  let consumedInitialTestMode = $state<TestDrawerMode | null>(null);

  const canEdit = $derived(access.allows('POST /api/v1/guardrails'));
  const canViewCredentials = $derived(access.allows('GET /api/v1/guardrail-credentials'));
  const canPreview = $derived(access.allows('GET /api/v1/guardrails/preview'));
  const canTry = $derived(
    access.allows('POST /api/v1/guardrails/compare') || access.allows('POST /api/v1/guardrails/evaluate')
  );
  const canTest = $derived(canPreview || canTry);

  const definitionsEnabled = $derived(
    tab === 'checks' ||
      tab === 'policies' ||
      ((tab === 'analytics' || testDrawerOpen) && access.allows('GET /api/v1/guardrails'))
  );
  const policiesEnabled = $derived(
    tab === 'policies' || tab === 'attachments' || (testDrawerOpen && access.allows('GET /api/v1/guardrail-policies'))
  );

  const definitions = createQuery(() => ({
    ...guardrailQueries.definitions(),
    enabled: definitionsEnabled,
    notifyOnChangeProps: 'all'
  }));
  const policies = createQuery(() => ({
    queryKey: guardrailKeys.policies(),
    queryFn: ({ signal }) => listPolicies(signal),
    enabled: policiesEnabled,
    notifyOnChangeProps: 'all'
  }));
  const attachments = createQuery(() => ({
    queryKey: guardrailKeys.attachments(),
    queryFn: ({ signal }) => listAttachments(signal),
    enabled: tab === 'attachments'
  }));
  const projects = createQuery(() => ({
    ...projectQueries.memberships(),
    enabled:
      (tab === 'checks' && (definitionOpen || (canViewCredentials && credentialsOpened))) ||
      (tab === 'policies' && (policyOpen || templatesOpen))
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
    analytics: 'Loading analytics…'
  };
  const inventory = $derived(
    combinedQuery({ checks: [definitions], policies: [policies], attachments: [attachments], analytics: [] }[tab])
  );
  const choices = $derived(tab === 'policies' ? definitions : tab === 'attachments' ? policies : null);
  const choiceName = $derived(tab === 'policies' ? 'checks' : 'policies');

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

  $effect(() => {
    if (initialCredentialsOpen) credentialsOpened = true;
  });

  $effect(() => {
    if (!initialTestMode) {
      consumedInitialTestMode = null;
      return;
    }
    if (consumedInitialTestMode !== initialTestMode && canTest) {
      consumedInitialTestMode = initialTestMode;
      openTestDrawer(initialTestMode);
    }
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

  function openTemplates() {
    templatesOpen = true;
  }

  function closeTemplates() {
    templatesOpen = false;
  }

  function openPolicyFromDraft(draft: PolicyDraft) {
    policyEditor += 1;
    selectedPolicy = null;
    policyForm = draft;
    lastProject = draft.project;
    templatesOpen = false;
    policyOpen = true;
  }

  function openTestDrawer(
    requestedMode?: TestDrawerMode,
    options?: { routeId?: string; keyId?: string; policyRevisionId?: string }
  ) {
    if (!canTest) return;
    const mode: TestDrawerMode =
      requestedMode === 'try' && canTry
        ? 'try'
        : requestedMode === 'preview' && canPreview
          ? 'preview'
          : canPreview
            ? 'preview'
            : 'try';
    testDrawerMode = mode;
    testRouteId = options?.routeId ?? '';
    testKeyId = options?.keyId ?? '';
    testPolicyRevisionId = options?.policyRevisionId ?? '';
    testDrawerOpen = true;
  }

  function closeTestDrawer() {
    testDrawerOpen = false;
    testRouteId = '';
    testKeyId = '';
    testPolicyRevisionId = '';
    if (initialTestMode) onCloseTestDrawer?.();
  }
</script>

{#if !templatesOpen}<QueryError query={projects} title="Projects didn’t load" />{/if}

{#if (canEdit && (tab === 'checks' || tab === 'policies')) || (canTest && tab !== 'analytics')}
  <div class="toolbar">
    <div class="page-actions">
      {#if canEdit && tab === 'checks'}
        <Button variant="primary" onclick={() => openDefinition(null)}>New check</Button>
      {:else if canEdit && tab === 'policies'}
        <Button variant="primary" disabled={!definitions.data} onclick={() => openPolicy(null)}>New policy</Button>
        <Button disabled={!definitions.data} onclick={openTemplates}>Use template</Button>
      {/if}
      {#if canTest}
        <Button onclick={() => openTestDrawer()}>Test guardrails</Button>
      {/if}
    </div>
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
    canCreate={canEdit}
    canRetire={access.allows('DELETE /api/v1/guardrails/{guardrail_id}')}
    onEdit={openDefinition}
    onRetire={retireDefinition}
    onRetired={async (value) => {
      if (selected?.id === value.id) closeDefinition();
      await definitions.refetch();
    }}
  />
  {#if canViewCredentials}
    <div class="credentials-disclosure">
      <Advanced label="Credentials" open={initialCredentialsOpen} bind:opened={credentialsOpened}>
        <CredentialsPanel projects={projects.data ?? []} />
      </Advanced>
    </div>
  {/if}
{:else if tab === 'policies'}
  <GuardrailPolicyTable
    query={policies}
    canEdit={canEdit && !!definitions.data}
    canRetire={access.allows('DELETE /api/v1/guardrail-policies/{policy_id}')}
    {canTry}
    onEdit={openPolicy}
    onUseTemplate={openTemplates}
    onTry={(policy) => openTestDrawer('try', { policyRevisionId: policy.revision_id })}
    onRetire={retirePolicy}
    onRetired={async (value) => {
      if (selectedPolicy?.policy_id === value.policy_id) closePolicy();
      await policies.refetch();
    }}
  />
{:else if tab === 'analytics'}
  <GuardrailAnalytics definitions={definitions.data ?? []} />
{:else}
  <QueryView query={inventory} loading={loadingLabels[tab]} errorTitle="Guardrails didn’t load" keepOnRefreshError>
    <GuardrailAttachments
      items={attachments.data?.items ?? []}
      policies={policies.data?.items ?? []}
      {canEdit}
      {refresh}
      onChanged={async () => {
        await client.invalidateQueries({ queryKey: guardrailKeys.root });
      }}
      onPreview={canPreview
        ? (attachment) =>
            openTestDrawer('preview', {
              routeId: attachment.scope === 'route' ? attachment.scope_id : '',
              keyId: attachment.scope === 'api-key' ? attachment.scope_id : ''
            })
        : undefined}
    />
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
{:else if tab === 'policies' && templatesOpen}
  <GuardrailPolicyTemplatesDialog
    definitions={definitions.data ?? []}
    {projects}
    initialProject={lastProject}
    {refresh}
    onSelect={openPolicyFromDraft}
    onClose={closeTemplates}
  />
{/if}

{#if testDrawerOpen && canTest}
  <GuardrailTestDrawer
    bind:mode={testDrawerMode}
    {canPreview}
    {canTry}
    initialRouteId={testRouteId}
    initialKeyId={testKeyId}
    initialPolicyRevisionId={testPolicyRevisionId}
    onClose={closeTestDrawer}
  />
{/if}

<style>
  .credentials-disclosure {
    margin-top: var(--space);
  }
</style>
