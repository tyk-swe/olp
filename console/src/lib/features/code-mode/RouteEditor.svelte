<script lang="ts">
  import { untrack } from 'svelte';
  import {
    saveCodeRoute,
    type CodeAccount,
    type CodePool,
    type CodeResearchService,
    type CodeRoute,
    type CodeRouteWrite
  } from '#lib/features/code-mode/api.js';
  import { poolKindLabels, type PaidTargetOption } from './presentation';

  import { validateRoute, type ResourceEditorProps } from './drafts';
  import ResourceEditorForm from './ResourceEditorForm.svelte';
  import CodePaidRoutingFields from './CodePaidRoutingFields.svelte';
  import CodePublicationOptIns from './CodePublicationOptIns.svelte';
  import CodeResearchFields from './CodeResearchFields.svelte';
  import { CODE_RESEARCH_SERVICES } from '#lib/management/enums.js';
  import CodeRewritingFields from './CodeRewritingFields.svelte';

  let {
    current,
    projectId,
    pools,
    providers = [],
    accounts,
    allowed,
    onDraftChange,
    onSaved,
    onCancel
  }: ResourceEditorProps<CodeRoute> & {
    pools: CodePool[];
    providers?: PaidTargetOption[];
    accounts: CodeAccount[];
  } = $props();
  const initial = untrack(() => current);
  let slug = $state(initial?.slug ?? '');
  let poolId = $state(initial?.pool_id ?? '');
  let maxBodyBytes = $state(initial?.max_body_bytes?.toString() ?? '');
  let models = $state(initial?.models.join('\n') ?? '');
  const draftModels = $derived(
    models
      .split(/[\s,]+/)
      .filter(
        (model, index, values) =>
          model !== '' && values.indexOf(model) === index
      )
  );
  let paidParticipation = $state(initial?.paid_participation ?? false);
  let paidTargets = $state(initial?.paid_targets ?? {});
  let paidFallbackTargets = $state(initial?.paid_fallback_targets ?? {});
  let enabled = $state(initial?.enabled ?? true);
  let modelRewriting = $state(initial?.model_rewriting ?? false);
  let aliases = $state(
    Object.entries(initial?.aliases ?? {})
      .map(([alias, target]) => `${alias}=${target}`)
      .join('\n')
  );
  let modelPools = $state(
    Object.entries(initial?.model_pools ?? {})
      .map(([publicName, targets]) => `${publicName}=${targets.join(',')}`)
      .join('\n')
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
  const researchAccounts = $derived(
    accounts.filter(
      (account) =>
        account.project_id === projectId &&
        account.research_eligible &&
        account.research_services?.length &&
        pools
          .find((pool) => pool.id === poolId)
          ?.account_ids.includes(account.id)
    )
  );
  $effect(() => {
    if (research && !researchAccount && researchAccounts.length === 1)
      researchAccount = researchAccounts[0].id;
  });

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

  function persist(input: CodeRouteWrite, requestId: string) {
    return saveCodeRoute(
      current
        ? { kind: 'update', body: input, current }
        : { kind: 'create', body: input, requestId }
    );
  }
</script>

<ResourceEditorForm
  title="route draft"
  creating={!current}
  {allowed}
  {validate}
  {persist}
  {onDraftChange}
  {onSaved}
  {onCancel}
>
  <p class="section-help">
    Saving changes only the draft. Publish to update the immutable route and its
    frozen provider connections, including after connection changes or adding an
    account from a new provider.
  </p>
  <div class="form-field">
    <label for="code-slug">Route slug</label>
    <input id="code-slug" bind:value={slug} required disabled={!!current} />
  </div>
  <div class="form-field">
    <label for="code-pool">Pool</label>
    <select
      id="code-pool"
      bind:value={poolId}
      onchange={() => (researchAccount = '')}
      required
    >
      <option value="">Choose a pool</option>
      {#each pools as pool (pool.id)}<option value={pool.id}>
          {pool.name} · {poolKindLabels[pool.kind]}
        </option>{/each}
      {#if poolId && !pools.some((p) => p.id === poolId)}
        <option value={poolId}>{poolId} · current selection</option>
      {/if}
    </select>
  </div>
  <div class="form-field">
    <label for="code-max-body">Maximum request body (bytes)</label>
    <input
      id="code-max-body"
      inputmode="numeric"
      bind:value={maxBodyBytes}
      placeholder="Installation limit"
    />
    <small>
      Limits encoded and decoded requests and client WebSocket messages, and
      cannot raise installation limits.
    </small>
  </div>
  <CodePaidRoutingFields
    bind:paidParticipation
    bind:paidTargets
    bind:paidFallbackTargets
    models={draftModels}
    {providers}
  />
  <div class="form-field">
    <label for="code-models">Native models</label>
    <textarea
      id="code-models"
      bind:value={models}
      required
      rows="3"
      placeholder="One native model identifier per line"></textarea>
    <small>
      Model names pass through unchanged. An allowed model is not proof of
      client or inference qualification.
    </small>
  </div>
  <CodeRewritingFields
    bind:modelRewriting
    bind:aliases
    bind:modelPools
    bind:recoveryAttempts
  />
  <CodePublicationOptIns
    bind:chatToCodex
    bind:messagesToCodex
    bind:chatToAntigravity
    bind:codexCLIIdentity
  />
  <CodeResearchFields
    bind:research
    bind:researchAccount
    bind:researchServices
    {researchAccounts}
    {services}
  />
  <label class="check-field">
    <input type="checkbox" bind:checked={enabled} />Enabled in next publication
  </label>
</ResourceEditorForm>
