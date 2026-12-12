<script lang="ts">
  import { untrack } from 'svelte';
  import Advanced from '#lib/components/Advanced.svelte';
  import { confirmAction } from '#lib/components/confirm.js';
  import CheckField from '#lib/components/CheckField.svelte';
  import FormField from '#lib/components/FormField.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import { CODE_RESEARCH_SERVICES } from '#lib/management/enums.js';
  import {
    publishCodeRouteWithRecovery,
    saveCodeRoute,
    type CodeAccount,
    type CodePool,
    type CodeResearchService,
    type CodeRoute,
    type CodeRouteWrite
  } from '#lib/features/code-mode/api.js';
  import CodePaidRoutingFields from './CodePaidRoutingFields.svelte';
  import CodePublicationOptIns from './CodePublicationOptIns.svelte';
  import CodeResearchFields from './CodeResearchFields.svelte';
  import CodeRewritingFields from './CodeRewritingFields.svelte';
  import { aliasesToRows, modelPoolsToRows, validateRoute, type AliasRow, type ModelPoolRow } from './routeDraft.js';
  import { type ResourceEditorProps } from '#lib/features/code-mode/drafts.js';
  import { poolAdapters, poolModels } from '#lib/features/code-mode/inventory.js';
  import ModelTagInput from '#lib/features/code-mode/ModelTagInput.svelte';
  import { adapterLabel, poolKindLabels, type PaidTargetOption } from '#lib/features/code-mode/presentation.js';
  import ResourceEditorForm from '#lib/features/code-mode/ResourceEditorForm.svelte';

  let {
    current,
    projectId,
    pools,
    providers = [],
    accounts,
    allowed,
    onDraftChange,
    onBusyChange,
    onSaved,
    onCancel
  }: ResourceEditorProps<CodeRoute> & {
    pools: CodePool[];
    providers?: PaidTargetOption[];
    accounts: CodeAccount[];
  } = $props();

  const initial = untrack(() => current);
  let persisted = $state<CodeRoute | undefined>(initial);
  let pendingPublishRequestId = $state<string | null>(null);
  let slug = $state(initial?.slug ?? '');
  let poolId = $state(initial?.pool_id ?? '');
  let maxBodyBytes = $state(initial?.max_body_bytes?.toString() ?? '');
  let models = $state<string[]>([...(initial?.models ?? [])]);
  let paidParticipation = $state(initial?.paid_participation ?? false);
  let paidTargets = $state(initial?.paid_targets ?? {});
  let paidFallbackTargets = $state(initial?.paid_fallback_targets ?? {});
  let enabled = $state(initial?.enabled ?? true);
  let modelRewriting = $state(initial?.model_rewriting ?? false);
  let aliases = $state<AliasRow[]>(aliasesToRows(initial?.aliases));
  let modelPools = $state<ModelPoolRow[]>(modelPoolsToRows(initial?.model_pools));
  let recoveryAttempts = $state(initial?.initial_recovery_attempts ?? 0);
  let translation = $state(initial?.translation ?? false);
  let codexCLIIdentity = $state(initial?.codex_cli_identity ?? false);
  let research = $state(!!initial?.tools);
  let researchAccount = $state(initial?.tools?.account_id ?? '');
  let researchServices = $state<CodeResearchService[]>(initial?.tools?.services ?? [...CODE_RESEARCH_SERVICES]);

  const serviceLabels: Record<CodeResearchService, string> = {
    search: 'Search',
    reader: 'Web reader',
    zread: 'Repository research'
  };
  const services = Object.entries(serviceLabels).map(([id, label]) => ({ id, label }));

  const selectedPool = $derived(pools.find((pool) => pool.id === poolId));
  const poolModelSuggestions = $derived(poolModels(selectedPool, accounts));
  const selectedAdapters = $derived(poolAdapters(selectedPool, accounts));
  const hasCodex = $derived(selectedAdapters.includes('codex'));
  const researchAccounts = $derived(
    accounts.filter(
      (account) =>
        account.project_id === projectId &&
        account.research_eligible &&
        account.research_services?.length &&
        selectedPool?.account_ids.includes(account.id)
    )
  );
  const showResearchSection = $derived(research || researchAccounts.length > 0);

  $effect(() => {
    if (research && !researchAccount && researchAccounts.length === 1) {
      researchAccount = researchAccounts[0].id;
    }
  });

  function handlePoolChange(nextPoolId: string) {
    poolId = nextPoolId;
    researchAccount = '';
    if (!initial && models.length === 0) {
      const nextPool = pools.find((pool) => pool.id === nextPoolId);
      const suggested = poolModels(nextPool, accounts);
      if (suggested.length) models = suggested;
    }
  }

  function validate() {
    return validateRoute({
      projectId,
      slug,
      poolId,
      maxBodyBytes,
      models,
      paidParticipation,
      paidTargets,
      paidFallbackTargets,
      enabled,
      modelRewriting,
      aliases,
      modelPools,
      recoveryAttempts,
      translation,
      codexCLIIdentity,
      research,
      researchAccount,
      researchAccounts,
      researchServices
    });
  }

  async function confirmPublish(input: CodeRouteWrite, mode: 'primary' | 'secondary'): Promise<boolean> {
    if (mode !== 'primary' || !input.codex_cli_identity || pendingPublishRequestId) return true;
    return confirmAction({
      title: `Publish ${input.slug} with Codex CLI identity?`,
      body: 'Codex CLI identity compatibility normalizes client identity headers and request structure on native Codex traffic. This may violate provider terms and risk account suspension.',
      confirmLabel: 'Publish'
    });
  }

  async function saveDraft(input: CodeRouteWrite, requestId: string) {
    const saved = await saveCodeRoute(
      persisted ? { kind: 'update', body: input, current: persisted } : { kind: 'create', body: input, requestId }
    );
    persisted = saved;
    return saved;
  }

  async function saveAndPublish(input: CodeRouteWrite, requestId: string) {
    if (persisted && pendingPublishRequestId) {
      const published = await publishCodeRouteWithRecovery(
        persisted,
        pendingPublishRequestId,
        (next) => (pendingPublishRequestId = next)
      );
      persisted = published;
      return published;
    }
    const saved = await saveCodeRoute(
      persisted
        ? { kind: 'update', body: input, current: persisted }
        : { kind: 'create', body: input, requestId: `${requestId}-save` }
    );
    persisted = saved;
    const published = await publishCodeRouteWithRecovery(
      saved,
      `${requestId}-publish`,
      (next) => (pendingPublishRequestId = next)
    );
    persisted = published;
    return published;
  }

  function poolOptionLabel(pool: CodePool): string {
    const adapters = poolAdapters(pool, accounts).map(adapterLabel);
    const suffix = adapters.length ? ` · ${adapters.join(', ')}` : '';
    return `${pool.name} (${poolKindLabels[pool.kind]}${suffix})`;
  }
</script>

<ResourceEditorForm
  title="route"
  creating={!persisted}
  {allowed}
  {validate}
  persist={saveAndPublish}
  confirmSubmit={confirmPublish}
  lockFields={!!pendingPublishRequestId}
  submitLabel={pendingPublishRequestId ? 'Retry publish' : 'Save & publish'}
  submittingLabel="Publishing…"
  secondarySubmitLabel={pendingPublishRequestId ? undefined : 'Save draft'}
  persistSecondary={saveDraft}
  {onDraftChange}
  {onBusyChange}
  {onSaved}
  {onCancel}
>
  {#snippet children({ fieldErrors, markDirty })}
    <InputField
      label="Route slug"
      hint={`Clients connect to /code/${slug.trim() || 'your-slug'}`}
      error={fieldErrors.slug}
      full
      bind:value={slug}
      disabled={!!persisted}
      placeholder="team-coding"
    />

    <FormField label="Account pool" error={fieldErrors.poolId} full>
      {#snippet control(attributes)}
        <select
          {...attributes}
          value={poolId}
          onchange={(event) => {
            handlePoolChange(event.currentTarget.value);
            markDirty();
          }}
        >
          <option value="">Choose a pool</option>
          {#each pools as pool (pool.id)}
            <option value={pool.id}>{poolOptionLabel(pool)}</option>
          {/each}
          {#if poolId && !pools.some((p) => p.id === poolId)}
            <option value={poolId}>{poolId} · current selection</option>
          {/if}
        </select>
      {/snippet}
    </FormField>

    <ModelTagInput
      label="Exposed models"
      bind:models
      suggestions={poolModelSuggestions}
      suggestionLabel="Available from selected pool"
      hint="Models served on this route. Pick from your pool or add custom IDs for paid API targets."
      error={fieldErrors.models}
      onchange={markDirty}
    />

    <CheckField label="Enabled in next publication" bind:checked={enabled} />

    <Advanced label="Protocol translation & compatibility" open={translation || codexCLIIdentity}>
      <CodePublicationOptIns bind:translation bind:codexCLIIdentity {hasCodex} />
    </Advanced>

    {#if showResearchSection}
      <Advanced label="Research tools (Z.ai MCP)" open={research}>
        <CodeResearchFields
          bind:research
          bind:researchAccount
          bind:researchServices
          {researchAccounts}
          {services}
          error={fieldErrors.researchAccount}
        />
      </Advanced>
    {/if}

    <Advanced
      label="Aliases & recovery"
      open={modelRewriting || recoveryAttempts > 0 || !!fieldErrors.aliases || !!fieldErrors.modelPools}
    >
      <CodeRewritingFields
        bind:modelRewriting
        bind:aliases
        bind:modelPools
        bind:recoveryAttempts
        {models}
        aliasError={fieldErrors.aliases}
        poolError={fieldErrors.modelPools}
        onchange={markDirty}
      />
    </Advanced>

    <Advanced label="Paid API targets & fallback" open={paidParticipation || !!fieldErrors.paidTargets}>
      <CodePaidRoutingFields
        bind:paidParticipation
        bind:paidTargets
        bind:paidFallbackTargets
        {models}
        {providers}
        {recoveryAttempts}
        error={fieldErrors.paidTargets}
      />
    </Advanced>

    <Advanced label="Request limits" open={!!maxBodyBytes || !!fieldErrors.maxBodyBytes}>
      <InputField
        label="Maximum request body (bytes)"
        hint="Optional override that can only lower the installation limit."
        error={fieldErrors.maxBodyBytes}
        full
        inputmode="numeric"
        bind:value={maxBodyBytes}
        placeholder="Installation limit"
      />
    </Advanced>
  {/snippet}
</ResourceEditorForm>
