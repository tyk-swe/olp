<script lang="ts">
  import { untrack } from 'svelte';
  import Advanced from '#lib/components/Advanced.svelte';
  import { confirmAction } from '#lib/components/confirm.js';
  import FormField from '#lib/components/FormField.svelte';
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
  import {
    aliasesToRows,
    modelPoolsToRows,
    validateRoute,
    type AliasRow,
    type ModelPoolRow,
    type ResourceEditorProps
  } from './drafts';
  import { poolAdapters, poolModels } from './inventory';
  import ModelTagInput from './ModelTagInput.svelte';
  import {
    adapterLabel,
    poolKindLabels,
    type PaidTargetOption
  } from './presentation';
  import ResourceEditorForm from './ResourceEditorForm.svelte';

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
  let modelPools = $state<ModelPoolRow[]>(
    modelPoolsToRows(initial?.model_pools)
  );
  let recoveryAttempts = $state(initial?.initial_recovery_attempts ?? 0);
  let chatToCodex = $state(initial?.chat_to_codex ?? false);
  let messagesToCodex = $state(initial?.messages_to_codex ?? false);
  let codexCLIIdentity = $state(initial?.codex_cli_identity ?? false);
  let chatToAntigravity = $state(initial?.chat_to_antigravity ?? false);
  let research = $state(!!initial?.tools);
  let researchAccount = $state(initial?.tools?.account_id ?? '');
  let researchServices = $state<CodeResearchService[]>(
    initial?.tools?.services ?? [...CODE_RESEARCH_SERVICES]
  );

  const serviceLabels: Record<CodeResearchService, string> = {
    search: 'Search',
    reader: 'Web reader',
    zread: 'Repository research'
  };
  const services = Object.entries(serviceLabels).map(([id, label]) => ({
    id,
    label
  }));

  const selectedPool = $derived(pools.find((pool) => pool.id === poolId));
  const poolModelSuggestions = $derived(poolModels(selectedPool, accounts));
  const selectedAdapters = $derived(poolAdapters(selectedPool, accounts));
  const hasCodex = $derived(selectedAdapters.includes('codex'));
  const hasAntigravity = $derived(selectedAdapters.includes('antigravity'));
  const showTranslationSection = $derived(
    hasCodex ||
      hasAntigravity ||
      chatToCodex ||
      messagesToCodex ||
      codexCLIIdentity ||
      chatToAntigravity
  );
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
      chatToCodex,
      messagesToCodex,
      codexCLIIdentity,
      chatToAntigravity,
      research,
      researchAccount,
      researchAccounts,
      researchServices
    });
  }

  async function confirmPublish(
    input: CodeRouteWrite,
    mode: 'primary' | 'secondary'
  ): Promise<boolean> {
    if (
      mode !== 'primary' ||
      !input.codex_cli_identity ||
      pendingPublishRequestId
    )
      return true;
    return confirmAction({
      title: `Publish ${input.slug} with Codex CLI identity?`,
      body: 'Codex CLI identity compatibility normalizes client identity headers and request structure on native Codex traffic. This may violate provider terms and risk account suspension.',
      confirmLabel: 'Publish'
    });
  }

  async function saveDraft(input: CodeRouteWrite, requestId: string) {
    const saved = await saveCodeRoute(
      persisted
        ? { kind: 'update', body: input, current: persisted }
        : { kind: 'create', body: input, requestId }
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
    <FormField
      label="Route slug"
      hint={`Clients connect to /code/${slug.trim() || 'your-slug'}`}
      error={fieldErrors.slug}
      full
    >
      {#snippet control(attributes)}
        <input
          {...attributes}
          bind:value={slug}
          disabled={!!persisted}
          placeholder="team-coding"
        />
      {/snippet}
    </FormField>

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

    <label class="check-field">
      <input type="checkbox" bind:checked={enabled} />Enabled in next
      publication
    </label>

    {#if showTranslationSection}
      <Advanced
        label="Protocol translation & compatibility"
        open={chatToCodex ||
          messagesToCodex ||
          codexCLIIdentity ||
          chatToAntigravity}
      >
        <CodePublicationOptIns
          bind:chatToCodex
          bind:messagesToCodex
          bind:chatToAntigravity
          bind:codexCLIIdentity
          {hasCodex}
          {hasAntigravity}
        />
      </Advanced>
    {/if}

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
      open={modelRewriting ||
        recoveryAttempts > 0 ||
        !!fieldErrors.aliases ||
        !!fieldErrors.modelPools}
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

    <Advanced
      label="Paid API targets & fallback"
      open={paidParticipation || !!fieldErrors.paidTargets}
    >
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

    <Advanced
      label="Request limits"
      open={!!maxBodyBytes || !!fieldErrors.maxBodyBytes}
    >
      <FormField
        label="Maximum request body (bytes)"
        hint="Optional override that can only lower the installation limit."
        error={fieldErrors.maxBodyBytes}
        full
      >
        {#snippet control(attributes)}
          <input
            {...attributes}
            inputmode="numeric"
            bind:value={maxBodyBytes}
            placeholder="Installation limit"
          />
        {/snippet}
      </FormField>
    </Advanced>
  {/snippet}
</ResourceEditorForm>
